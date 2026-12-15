package kiwix

import (
	"bytes"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/manifest"
)

// book is one ZIM file the library serves.
type book struct {
	id       string
	file     string
	storeID  string
	supplyID string
	item     *manifest.Supply
	info     *zimInfo
	mtime    time.Time
}

type xmlLibrary struct {
	XMLName xml.Name  `xml:"library"`
	Version string    `xml:"version,attr"`
	Books   []xmlBook `xml:"book"`
}

type xmlBook struct {
	ID              string `xml:"id,attr"`
	Path            string `xml:"path,attr"`
	Title           string `xml:"title,attr,omitempty"`
	Description     string `xml:"description,attr,omitempty"`
	Language        string `xml:"language,attr,omitempty"`
	Creator         string `xml:"creator,attr,omitempty"`
	Publisher       string `xml:"publisher,attr,omitempty"`
	Name            string `xml:"name,attr,omitempty"`
	Flavour         string `xml:"flavour,attr,omitempty"`
	Tags            string `xml:"tags,attr,omitempty"`
	FaviconMimeType string `xml:"faviconMimeType,attr,omitempty"`
	Favicon         string `xml:"favicon,attr,omitempty"`
	Date            string `xml:"date,attr,omitempty"`
	ArticleCount    int64  `xml:"articleCount,attr,omitempty"`
	MediaCount      int64  `xml:"mediaCount,attr,omitempty"`
	Size            int64  `xml:"size,attr,omitempty"`
}

// libraryXML renders books in kiwix's library.xml format. Each book's path is its link in linkDir, named after the
// book id, so kiwix-serve's name for the book is the id.
func libraryXML(books []*book, linkDir string) ([]byte, error) {
	lib := xmlLibrary{Version: "20110515", Books: []xmlBook{}}
	for _, b := range books {
		i := b.info
		xb := xmlBook{
			ID: i.UUID, Path: filepath.Join(linkDir, b.id+".zim"),
			Title: i.Title, Description: i.Description, Language: i.Language, Creator: i.Creator,
			Publisher: i.Publisher, Name: i.Name, Flavour: i.Flavour, Tags: i.Tags, Date: i.Date,
			ArticleCount: i.ArticleCount, MediaCount: i.MediaCount, Size: i.Bytes >> 10,
		}
		if len(i.Favicon) > 0 {
			xb.FaviconMimeType, xb.Favicon = i.FaviconMime, base64.StdEncoding.EncodeToString(i.Favicon)
		}
		lib.Books = append(lib.Books, xb)
	}
	var buf bytes.Buffer
	buf.WriteString(xml.Header)
	enc := xml.NewEncoder(&buf)
	enc.Indent("", "  ")
	if err := enc.Encode(lib); err != nil {
		return nil, err
	}
	buf.WriteByte('\n')
	return buf.Bytes(), nil
}

// writeAtomic writes data to path through a temporary file and a rename, so kiwix-serve never reads a partial file.
func writeAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// syncLinks points linkDir/<id>.zim at each book's file and removes links to books that are gone.
func syncLinks(linkDir string, books []*book) error {
	if err := os.MkdirAll(linkDir, 0o755); err != nil {
		return err
	}
	want := map[string]bool{}
	for _, b := range books {
		name := b.id + ".zim"
		want[name] = true
		link := filepath.Join(linkDir, name)
		if cur, err := os.Readlink(link); err == nil && cur == b.file {
			continue
		}
		tmp := filepath.Join(linkDir, "."+name+".tmp")
		_ = os.Remove(tmp)
		if err := os.Symlink(b.file, tmp); err != nil {
			return err
		}
		if err := os.Rename(tmp, link); err != nil {
			_ = os.Remove(tmp)
			return err
		}
	}
	ents, err := os.ReadDir(linkDir)
	if err != nil {
		return err
	}
	for _, e := range ents {
		if !want[e.Name()] && e.Type()&os.ModeSymlink != 0 {
			_ = os.Remove(filepath.Join(linkDir, e.Name()))
		}
	}
	return nil
}

var (
	dateSuffix = regexp.MustCompile(`_\d{4}-\d{2}$`)
	validID    = regexp.MustCompile(`^[a-z0-9_.-]+$`)
	badIDChars = regexp.MustCompile(`[^a-z0-9_.-]+`)
)

// idCandidates returns the ids a ZIM file may take, best first: kiwix-serve's name for the file without its date,
// then the ZIM's Name and Flavour metadata.
func idCandidates(file string, info *zimInfo) []string {
	stem := filepath.Base(file)
	if i := strings.LastIndex(strings.ToLower(stem), ".zim"); i > 0 {
		stem = stem[:i]
	}
	stem = strings.TrimLeft(stem, ".")
	var out []string
	add := func(s string) {
		s = strings.ReplaceAll(strings.ToLower(s), "+", "plus")
		s = strings.Trim(badIDChars.ReplaceAllString(s, "_"), "_.-")
		s = dateSuffix.ReplaceAllString(s, "")
		if s != "" && validID.MatchString(s) && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	add(stem)
	if info.Name != "" {
		name := info.Name
		if f := strings.TrimPrefix(info.Flavour, "_"); f != "" {
			name += "_" + f
		}
		add(name)
	}
	if len(out) == 0 {
		add("book_" + strings.ReplaceAll(info.UUID, "-", "")[:12])
	}
	return out
}

// assignIDs gives every book a unique id. Books must be in a stable order; earlier books win their first choice.
func assignIDs(books []*book) {
	taken := map[string]bool{}
	for _, b := range books {
		cands := idCandidates(b.file, b.info)
		b.id = ""
		for _, c := range cands {
			if !taken[c] {
				b.id = c
				break
			}
		}
		for n := 2; b.id == ""; n++ {
			if c := cands[0] + "-" + strconv.Itoa(n); !taken[c] {
				b.id = c
			}
		}
		taken[b.id] = true
	}
}

// iso6393 maps the ISO 639-3 codes ZIM files use to the ISO 639-1 codes BCP 47 prefers.
var iso6393 = map[string]string{
	"afr": "af", "amh": "am", "ara": "ar", "aze": "az", "bel": "be", "ben": "bn", "bod": "bo", "bos": "bs",
	"bre": "br", "bul": "bg", "cat": "ca", "ces": "cs", "cym": "cy", "dan": "da", "deu": "de", "ell": "el",
	"eng": "en", "epo": "eo", "est": "et", "eus": "eu", "fas": "fa", "fin": "fi", "fra": "fr", "fry": "fy",
	"gle": "ga", "glg": "gl", "grn": "gn", "guj": "gu", "hat": "ht", "hau": "ha", "heb": "he", "hin": "hi",
	"hrv": "hr", "hun": "hu", "hye": "hy", "ibo": "ig", "ind": "id", "isl": "is", "ita": "it", "jpn": "ja",
	"kan": "kn", "kat": "ka", "kaz": "kk", "khm": "km", "kin": "rw", "kir": "ky", "kor": "ko", "kur": "ku",
	"lao": "lo", "lat": "la", "lav": "lv", "lin": "ln", "lit": "lt", "ltz": "lb", "mal": "ml", "mar": "mr",
	"mkd": "mk", "mlg": "mg", "mlt": "mt", "mon": "mn", "mri": "mi", "msa": "ms", "mya": "my", "nep": "ne",
	"nld": "nl", "nob": "nb", "nno": "nn", "nor": "no", "nya": "ny", "oci": "oc", "orm": "om", "pan": "pa",
	"pol": "pl", "por": "pt", "pus": "ps", "que": "qu", "ron": "ro", "rus": "ru", "sin": "si", "slk": "sk",
	"slv": "sl", "smo": "sm", "sna": "sn", "som": "so", "spa": "es", "sqi": "sq", "srp": "sr", "swa": "sw",
	"swe": "sv", "tam": "ta", "tat": "tt", "tel": "te", "tgk": "tg", "tgl": "tl", "tha": "th", "tir": "ti",
	"ton": "to", "tuk": "tk", "tur": "tr", "uig": "ug", "ukr": "uk", "urd": "ur", "uzb": "uz", "vie": "vi",
	"wol": "wo", "xho": "xh", "yid": "yi", "yor": "yo", "zho": "zh", "zul": "zu", "ful": "ff", "cos": "co",
}

var langTag = regexp.MustCompile(`^[a-z]{2,3}(-[A-Za-z0-9]{2,8})*$`)

// bookLanguage returns a BCP 47 tag for a book: its first ZIM language, else the supply's first language.
func bookLanguage(b *book) string {
	first, _, _ := strings.Cut(b.info.Language, ",")
	first = strings.ToLower(strings.TrimSpace(first))
	if l, ok := iso6393[first]; ok {
		return l
	}
	if first != "" && first != "mul" && first != "und" && langTag.MatchString(first) {
		return first
	}
	if b.item != nil && len(b.item.Languages) > 0 && langTag.MatchString(b.item.Languages[0]) {
		return b.item.Languages[0]
	}
	if first != "" && langTag.MatchString(first) {
		return first
	}
	return "und"
}

// primaryLang is a tag's language subtag, lower-cased.
func primaryLang(tag string) string {
	p, _, _ := strings.Cut(tag, "-")
	return strings.ToLower(p)
}

func bookDate(b *book) string {
	if d := b.info.Date; len(d) >= 10 {
		if _, err := time.Parse(time.DateOnly, d[:10]); err == nil {
			return d[:10]
		}
	}
	if !b.mtime.IsZero() {
		return b.mtime.UTC().Format(time.DateOnly)
	}
	return "1970-01-01"
}

// publicTags drops kiwix's internal "_key:value" tags.
func publicTags(tags string) []string {
	var out []string
	for t := range strings.SplitSeq(tags, ";") {
		t = strings.TrimSpace(t)
		if t != "" && !strings.HasPrefix(t, "_") {
			out = append(out, t)
		}
	}
	return out
}

func zimFiles(dir string, files []string) ([]string, error) {
	var out []string
	for _, f := range files {
		if isZIM(f) {
			out = append(out, filepath.Join(dir, f))
		}
	}
	if len(out) > 0 || dir == "" {
		return out, nil
	}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && isZIM(p) {
			out = append(out, p)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("kiwix: scan %s: %w", dir, err)
	}
	slices.Sort(out)
	return out, nil
}

func isZIM(name string) bool {
	return strings.EqualFold(filepath.Ext(name), ".zim") && !strings.HasPrefix(filepath.Base(name), ".")
}
