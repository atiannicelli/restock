// Package containerimage implements the container-image adapter and the oci-manifest size resolver. It downloads OCI
// images by digest straight from their registries, with no container runtime, and saves them as one OCI image-layout
// archive (images.tar) that Apple's `container image load` reads with no internet. It can also stow the Linux
// kernel the runtime boots its virtual machines with.
package containerimage

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/klauspost/compress/zstd"

	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/fileset"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/download"
)

// Name is the adapter name in the manifest.
const Name = "container-image"

// Files a built version holds.
const (
	ImagesFile = "images.tar"
	KernelFile = "kernel/vmlinux"
	kernelDL   = "kernel.tar.zst"
)

// Media types.
const (
	OCIIndex       = "application/vnd.oci.image.index.v1+json"
	OCIManifest    = "application/vnd.oci.image.manifest.v1+json"
	DockerList     = "application/vnd.docker.distribution.manifest.list.v2+json"
	DockerManifest = "application/vnd.docker.distribution.manifest.v2+json"
)

// Accept is the Accept header for manifest requests.
var Accept = strings.Join([]string{OCIIndex, DockerList, OCIManifest, DockerManifest}, ", ")

var refRe = regexp.MustCompile(`^([a-z0-9.-]+(?::[0-9]+)?)/([a-z0-9._/-]+):([A-Za-z0-9_.-]+)@sha256:([a-f0-9]{64})$`)

// Config is $defs/config-container-image.
type Config struct {
	Images   []string `json:"images"`
	Platform string   `json:"platform,omitempty"`
	Version  string   `json:"version,omitempty"`
	Kernel   *Kernel  `json:"kernel,omitempty"`
}

// Kernel is a kernel inside a .tar.zst release archive.
type Kernel struct {
	URL    string `json:"url"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
	Member string `json:"member"`
}

// Ref is a parsed image reference.
type Ref struct {
	// Registry is the host the reference names (docker.io for Docker Hub).
	Registry string
	Repo     string
	Tag      string
	// Digest is the pinned digest, "sha256:<hex>".
	Digest string
}

// Name is the reference without the digest, which is the name the image is loaded as.
func (r Ref) Name() string { return r.Registry + "/" + r.Repo + ":" + r.Tag }

// Host is the registry's API host.
func (r Ref) Host() string {
	if r.Registry == "docker.io" {
		return "registry-1.docker.io"
	}
	return r.Registry
}

// ParseRef parses registry/repo:tag@sha256:<hex>.
func ParseRef(s string) (Ref, error) {
	m := refRe.FindStringSubmatch(s)
	if m == nil {
		return Ref{}, fmt.Errorf("%s: %q is not registry/repository:tag@sha256:<digest>", Name, s)
	}
	return Ref{Registry: m[1], Repo: m[2], Tag: m[3], Digest: "sha256:" + m[4]}, nil
}

func decode(req core.Request) (*Config, []Ref, error) {
	var c Config
	if err := fileset.Decode(req, Name, &c); err != nil {
		return nil, nil, err
	}
	if len(c.Images) == 0 {
		return nil, nil, fmt.Errorf("%s: config needs images", Name)
	}
	if c.Platform != "" && c.Platform != "linux/arm64" {
		return nil, nil, fmt.Errorf("%s: platform %q isn't supported", Name, c.Platform)
	}
	refs := make([]Ref, 0, len(c.Images))
	for _, s := range c.Images {
		r, err := ParseRef(s)
		if err != nil {
			return nil, nil, err
		}
		refs = append(refs, r)
	}
	return &c, refs, nil
}

// Descriptor is an OCI content descriptor.
type Descriptor struct {
	MediaType   string            `json:"mediaType"`
	Digest      string            `json:"digest"`
	Size        int64             `json:"size"`
	Platform    *Platform         `json:"platform,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty"`
}

// Platform is a descriptor's platform.
type Platform struct {
	Architecture string `json:"architecture"`
	OS           string `json:"os"`
	Variant      string `json:"variant,omitempty"`
}

type manifest struct {
	MediaType string       `json:"mediaType"`
	Manifests []Descriptor `json:"manifests"`
	Config    *Descriptor  `json:"config"`
	Layers    []Descriptor `json:"layers"`
}

// Image is one image of a version: the platform manifest that is loaded and the name it is loaded as.
type Image struct {
	Name      string `json:"name"`
	Manifest  string `json:"manifest"`
	MediaType string `json:"media_type"`
	Size      int64  `json:"size"`
}

// Client returns c wrapped so that registry requests carry an anonymous pull token and manifest requests ask for
// OCI and Docker manifests. Requests to other hosts, such as the CDNs that blobs redirect to, pass through untouched.
func Client(c *http.Client) *http.Client {
	if c == nil {
		c = http.DefaultClient
	}
	base := c.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	cc := *c
	cc.Transport = &authTransport{base: base, tokens: map[string]string{}}
	return &cc
}

var pathRe = regexp.MustCompile(`^/v2/(.+)/(manifests|blobs)/[^/]+$`)

type authTransport struct {
	base   http.RoundTripper
	mu     sync.Mutex
	tokens map[string]string
}

func (t *authTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	pm := pathRe.FindStringSubmatch(req.URL.Path)
	if pm == nil || req.Header.Get("Authorization") != "" {
		return t.base.RoundTrip(req)
	}
	key := req.URL.Host + "/" + pm[1]
	r := req.Clone(req.Context())
	if pm[2] == "manifests" && r.Header.Get("Accept") == "" {
		r.Header.Set("Accept", Accept)
	}
	t.mu.Lock()
	tok := t.tokens[key]
	t.mu.Unlock()
	if tok != "" {
		r.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := t.base.RoundTrip(r)
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		return resp, err
	}
	tok, terr := t.token(req.Context(), resp.Header.Get("WWW-Authenticate"))
	if terr != nil {
		return resp, nil
	}
	_ = resp.Body.Close()
	t.mu.Lock()
	t.tokens[key] = tok
	t.mu.Unlock()
	r = r.Clone(req.Context())
	r.Header.Set("Authorization", "Bearer "+tok)
	return t.base.RoundTrip(r)
}

var challengeRe = regexp.MustCompile(`(\w+)="([^"]*)"`)

// insecureRealm lets tests use a plain-HTTP token server.
var insecureRealm = false

// token answers a Bearer challenge anonymously.
func (t *authTransport) token(ctx context.Context, challenge string) (string, error) {
	if !strings.HasPrefix(strings.ToLower(challenge), "bearer ") {
		return "", errors.New("not a bearer challenge")
	}
	p := map[string]string{}
	for _, m := range challengeRe.FindAllStringSubmatch(challenge, -1) {
		p[strings.ToLower(m[1])] = m[2]
	}
	if !strings.HasPrefix(p["realm"], "https://") && !(insecureRealm && strings.HasPrefix(p["realm"], "http://")) {
		return "", errors.New("token realm isn't https")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p["realm"], nil)
	if err != nil {
		return "", err
	}
	q := req.URL.Query()
	if p["service"] != "" {
		q.Set("service", p["service"])
	}
	if p["scope"] != "" {
		q.Set("scope", p["scope"])
	}
	req.URL.RawQuery = q.Encode()
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("token: %s", resp.Status)
	}
	var body struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err != nil {
		return "", err
	}
	if body.Token == "" {
		body.Token = body.AccessToken
	}
	if body.Token == "" {
		return "", errors.New("token: empty")
	}
	return body.Token, nil
}

// registryBase is the scheme and host for a registry; tests point it at a local server.
var registryBase = func(r Ref) string { return "https://" + r.Host() }

func manifestURL(r Ref, digest string) string {
	return fmt.Sprintf("%s/v2/%s/manifests/%s", registryBase(r), r.Repo, digest)
}

func blobURL(r Ref, digest string) string {
	return fmt.Sprintf("%s/v2/%s/blobs/%s", registryBase(r), r.Repo, digest)
}

func getManifest(ctx context.Context, c *http.Client, r Ref, digest string) ([]byte, *manifest, string, error) {
	h := http.Header{}
	h.Set("Accept", Accept)
	body, hdr, err := download.Get(ctx, c, manifestURL(r, digest), h, 4<<20)
	if err != nil {
		return nil, nil, "", fmt.Errorf("%s: manifest %s for %s: %w", Name, digest, r.Name(), err)
	}
	sum := sha256.Sum256(body)
	if got := "sha256:" + hex.EncodeToString(sum[:]); got != digest {
		return nil, nil, "", fmt.Errorf("%s: %w: %s manifest is %s, want %s", Name, core.ErrChecksum, r.Name(), got, digest)
	}
	var m manifest
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, nil, "", fmt.Errorf("%s: %w: manifest for %s: %v", Name, core.ErrFormat, r.Name(), err)
	}
	mt := m.MediaType
	if mt == "" && hdr != nil {
		mt = strings.TrimSpace(strings.Split(hdr.Get("Content-Type"), ";")[0])
	}
	if mt == "" {
		mt = OCIManifest
		if len(m.Manifests) > 0 {
			mt = OCIIndex
		}
	}
	return body, &m, mt, nil
}

func isIndex(mt string) bool { return mt == OCIIndex || mt == DockerList }

// Adapter is the container-image adapter.
type Adapter struct{}

func (Adapter) Name() string { return Name }

// Check reads each image's manifests. The version's files are every blob of the linux/arm64 images, named
// blobs/sha256/<hex> as in an OCI image layout, plus the kernel archive. The pinned digests make the version
// fixed, so the ID is the manifest's version or a hash of the digests.
func (Adapter) Check(ctx context.Context, env *core.Env, req core.Request) (*core.Version, error) {
	c, refs, err := decode(req)
	if err != nil {
		return nil, err
	}
	client := Client(env.HTTP)
	seen := map[string]bool{}
	var files []core.RemoteFile
	add := func(r Ref, d Descriptor, isManifest bool) {
		if seen[d.Digest] {
			return
		}
		seen[d.Digest] = true
		u := blobURL(r, d.Digest)
		if isManifest {
			u = manifestURL(r, d.Digest)
		}
		hexd := strings.TrimPrefix(d.Digest, "sha256:")
		files = append(files, core.RemoteFile{
			Name: "blobs/sha256/" + hexd, URL: u, Bytes: d.Size,
			Checksum: &core.Checksum{Algorithm: "sha256", Value: hexd},
		})
	}
	var images []Image
	for _, r := range refs {
		body, m, mt, err := getManifest(ctx, client, r, r.Digest)
		if err != nil {
			return nil, err
		}
		img := Image{Name: r.Name(), Manifest: r.Digest, MediaType: mt, Size: int64(len(body))}
		if isIndex(mt) {
			d, ok := pickArm64(m.Manifests)
			if !ok {
				return nil, fmt.Errorf("%s: %w: %s has no linux/arm64 image", Name, core.ErrNotFound, r.Name())
			}
			body, m, mt, err = getManifest(ctx, client, r, d.Digest)
			if err != nil {
				return nil, err
			}
			if isIndex(mt) {
				return nil, fmt.Errorf("%s: %w: %s nests indexes", Name, core.ErrFormat, r.Name())
			}
			img = Image{Name: r.Name(), Manifest: d.Digest, MediaType: mt, Size: int64(len(body))}
		}
		if m.Config == nil || len(m.Layers) == 0 {
			return nil, fmt.Errorf("%s: %w: %s manifest has no config or layers", Name, core.ErrFormat, r.Name())
		}
		add(r, Descriptor{Digest: img.Manifest, Size: img.Size}, true)
		for _, d := range append([]Descriptor{*m.Config}, m.Layers...) {
			if d.Size < 0 || !strings.HasPrefix(d.Digest, "sha256:") || len(d.Digest) != 71 {
				return nil, fmt.Errorf("%s: %w: %s has a bad blob descriptor", Name, core.ErrFormat, r.Name())
			}
			add(r, d, false)
		}
		images = append(images, img)
	}
	h := sha256.New()
	for _, img := range images {
		fmt.Fprintf(h, "%s@%s\n", img.Name, img.Manifest)
	}
	if k := c.Kernel; k != nil {
		files = append(files, core.RemoteFile{Name: kernelDL, URL: k.URL, Bytes: k.Bytes,
			Checksum: &core.Checksum{Algorithm: "sha256", Value: k.SHA256}})
		fmt.Fprintf(h, "kernel %s %s\n", k.SHA256, k.Member)
	}
	sum := hex.EncodeToString(h.Sum(nil))
	id := c.Version
	if id == "" {
		id = "sha256-" + sum[:16]
	}
	return &core.Version{ID: id, Files: files, ContentHash: "sha256:" + sum, Meta: map[string]any{"images": images}}, nil
}

// pickArm64 picks the linux/arm64 manifest of an index, preferring variant v8. Attestation manifests have an
// unknown platform and are skipped.
func pickArm64(ds []Descriptor) (Descriptor, bool) {
	var best Descriptor
	found := false
	for _, d := range ds {
		p := d.Platform
		if p == nil || p.OS != "linux" || p.Architecture != "arm64" {
			continue
		}
		if !found || p.Variant == "v8" {
			best, found = d, true
		}
	}
	return best, found
}

// Images reads the images a version holds from its meta.
func Images(v *core.Version) ([]Image, error) {
	b, err := json.Marshal(v.Meta["images"])
	if err != nil {
		return nil, err
	}
	var out []Image
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s: %w: version %s lists no images", Name, core.ErrFormat, v.ID)
	}
	return out, nil
}

// unpack makes fileset put downloads in staging/dl, so Build writes staging/out from them.
const unpack = "oci"

func withClient(env *core.Env) *core.Env {
	e := *env
	e.HTTP = Client(env.HTTP)
	return &e
}

func (Adapter) Fetch(ctx context.Context, env *core.Env, req core.Request, v *core.Version, staging string, p core.Progress) error {
	if _, _, err := decode(req); err != nil {
		return err
	}
	if built(staging) {
		return nil
	}
	return fileset.Fetch(ctx, withClient(env), v, staging, unpack, p)
}

func (Adapter) Verify(ctx context.Context, env *core.Env, req core.Request, v *core.Version, staging string) error {
	if _, _, err := decode(req); err != nil {
		return err
	}
	return fileset.Verify(ctx, env, v, staging, unpack)
}

func built(staging string) bool {
	_, errOut := os.Stat(filepath.Join(staging, "out", ImagesFile))
	_, errDL := os.Stat(filepath.Join(staging, "dl"))
	return errOut == nil && errDL != nil
}

// Build extracts the kernel to out/kernel/vmlinux and writes out/images.tar, an OCI image layout holding every
// image, deleting each blob once it is in the archive so the build needs little more space than the download.
func (Adapter) Build(ctx context.Context, env *core.Env, req core.Request, v *core.Version, staging string, p core.Progress) error {
	c, _, err := decode(req)
	if err != nil {
		return err
	}
	if built(staging) {
		return nil
	}
	images, err := Images(v)
	if err != nil {
		return err
	}
	dl := filepath.Join(staging, "dl")
	out := filepath.Join(staging, "out")
	if err := os.RemoveAll(out); err != nil {
		return err
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	if c.Kernel != nil {
		if p != nil {
			p(0, 2, "extracting the kernel")
		}
		if err := ExtractMember(ctx, filepath.Join(dl, kernelDL), c.Kernel.Member, filepath.Join(out, filepath.FromSlash(KernelFile))); err != nil {
			return err
		}
	}
	if p != nil {
		p(1, 2, "saving the images")
	}
	var blobs []string
	for _, f := range v.Files {
		if strings.HasPrefix(f.Name, "blobs/") {
			blobs = append(blobs, f.Name)
		}
	}
	if err := WriteLayout(ctx, filepath.Join(out, ImagesFile), images, dl, blobs, true); err != nil {
		return err
	}
	if p != nil {
		p(2, 2, "")
	}
	return os.RemoveAll(dl)
}

// WriteLayout writes an OCI image-layout tar at dest: oci-layout, an index.json naming each image, and the blobs
// (paths relative to dir). With consume, each blob is deleted once written.
func WriteLayout(ctx context.Context, dest string, images []Image, dir string, blobs []string, consume bool) error {
	index := struct {
		SchemaVersion int          `json:"schemaVersion"`
		MediaType     string       `json:"mediaType"`
		Manifests     []Descriptor `json:"manifests"`
	}{SchemaVersion: 2, MediaType: OCIIndex}
	for _, img := range images {
		index.Manifests = append(index.Manifests, Descriptor{
			MediaType: img.MediaType, Digest: img.Manifest, Size: img.Size,
			Platform: &Platform{Architecture: "arm64", OS: "linux"},
			Annotations: map[string]string{
				"io.containerd.image.name":          img.Name,
				"org.opencontainers.image.ref.name": img.Name,
			},
		})
	}
	idx, err := json.Marshal(index)
	if err != nil {
		return err
	}
	tmp := dest + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	defer f.Close()
	tw := tar.NewWriter(f)
	hdr := func(name string, size int64, dir bool) error {
		h := &tar.Header{Name: name, Mode: 0o644, Size: size, Typeflag: tar.TypeReg, Format: tar.FormatPAX}
		if dir {
			h.Mode, h.Typeflag, h.Size = 0o755, tar.TypeDir, 0
		}
		return tw.WriteHeader(h)
	}
	for _, e := range []struct {
		name string
		b    []byte
	}{{"oci-layout", []byte(`{"imageLayoutVersion":"1.0.0"}`)}, {"index.json", idx}} {
		if err := hdr(e.name, int64(len(e.b)), false); err != nil {
			return err
		}
		if _, err := tw.Write(e.b); err != nil {
			return err
		}
	}
	if err := hdr("blobs/", 0, true); err != nil {
		return err
	}
	if err := hdr("blobs/sha256/", 0, true); err != nil {
		return err
	}
	sorted := append([]string(nil), blobs...)
	sort.Strings(sorted)
	for _, name := range sorted {
		if err := ctx.Err(); err != nil {
			return err
		}
		src, err := fileset.SafeJoin(dir, name)
		if err != nil {
			return err
		}
		if err := copyInto(tw, src, name, hdr); err != nil {
			return err
		}
		if consume {
			if err := os.Remove(src); err != nil {
				return err
			}
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, dest)
}

func copyInto(tw *tar.Writer, src, name string, hdr func(string, int64, bool) error) error {
	bf, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("%w: %s is missing", core.ErrFormat, name)
	}
	defer bf.Close()
	st, err := bf.Stat()
	if err != nil {
		return err
	}
	if err := hdr(name, st.Size(), false); err != nil {
		return err
	}
	_, err = io.Copy(tw, bf)
	return err
}

// ExtractMember copies one regular file out of a .tar.zst archive to dest.
func ExtractMember(ctx context.Context, archive, member, dest string) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	zr, err := zstd.NewReader(f)
	if err != nil {
		return fmt.Errorf("%w: %s: %v", core.ErrFormat, filepath.Base(archive), err)
	}
	defer zr.Close()
	tr := tar.NewReader(zr)
	want := strings.TrimPrefix(member, "./")
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		h, err := tr.Next()
		if err == io.EOF {
			return fmt.Errorf("%w: %s has no %s", core.ErrFormat, filepath.Base(archive), member)
		}
		if err != nil {
			return fmt.Errorf("%w: %s: %v", core.ErrFormat, filepath.Base(archive), err)
		}
		if strings.TrimPrefix(h.Name, "./") != want {
			continue
		}
		if h.Typeflag != tar.TypeReg {
			return fmt.Errorf("%w: %s in %s isn't a regular file", core.ErrFormat, member, filepath.Base(archive))
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}
		tmp := dest + ".part"
		out, err := os.Create(tmp)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, tr)
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			os.Remove(tmp)
			return err
		}
		return os.Rename(tmp, dest)
	}
}

// ManifestResolver is the oci-manifest resolver: the blob sizes the manifests list, plus the kernel archive. It
// reads only manifests, so it is exact and cheap.
type ManifestResolver struct{}

func (ManifestResolver) Name() string { return "oci-manifest" }

func (ManifestResolver) Resolve(ctx context.Context, env *core.Env, req core.Request, v *core.Version) (*core.Size, error) {
	v, err := fileset.Resolve(ctx, env, req, v, Adapter{}.Check)
	if err != nil {
		return nil, err
	}
	return fileset.SizeOf(ctx, env, v, false)
}

// ImageNames returns the names in the index.json of an images.tar that WriteLayout wrote, in order.
func ImageNames(archive string) ([]string, error) {
	f, err := os.Open(archive)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	tr := tar.NewReader(f)
	for {
		h, err := tr.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil, fmt.Errorf("%s has no index.json: %w", archive, core.ErrFormat)
			}
			return nil, err
		}
		if strings.TrimPrefix(h.Name, "./") != "index.json" {
			continue
		}
		var idx struct {
			Manifests []Descriptor `json:"manifests"`
		}
		if err := json.NewDecoder(io.LimitReader(tr, 1<<20)).Decode(&idx); err != nil {
			return nil, fmt.Errorf("%s: index.json: %w", archive, err)
		}
		var out []string
		for _, m := range idx.Manifests {
			if n := m.Annotations["org.opencontainers.image.ref.name"]; n != "" {
				out = append(out, n)
			}
		}
		return out, nil
	}
}
