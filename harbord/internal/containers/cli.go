package containers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
)

// Runtime is what the agent needs from Apple's container runtime. CLI implements it; tests use a fake.
type Runtime interface {
	// SystemRunning reports whether the runtime's API server answers.
	SystemRunning(ctx context.Context) bool
	// SystemStart starts the runtime with its state in appRoot. installKernel lets it download its default kernel.
	SystemStart(ctx context.Context, appRoot string, installKernel bool) error
	SystemStop(ctx context.Context) error
	SetKernel(ctx context.Context, path string) error
	HasImage(ctx context.Context, ref string) bool
	LoadImages(ctx context.Context, archive string) error
	HasNetwork(ctx context.Context, name string) bool
	CreateNetwork(ctx context.Context, n Network) error
	// Volumes maps each volume to its disk image.
	Volumes(ctx context.Context) (map[string]string, error)
	CreateVolume(ctx context.Context, v Volume) error
	// List returns every container, running or not.
	List(ctx context.Context) ([]ContainerState, error)
	Run(ctx context.Context, c Container) error
	Stop(ctx context.Context, name string) error
	Remove(ctx context.Context, name string) error
	Exec(ctx context.Context, name string, args []string, stdin io.Reader, stdout io.Writer) error
}

// CLI drives the `container` command.
type CLI struct {
	// Path is the container binary.
	Path string
	// Env is the environment of every call, including CONTAINER_APP_ROOT: every command but `system start` honours it.
	Env []string
}

var _ Runtime = (*CLI)(nil)

func (c *CLI) cmd(ctx context.Context, stdin io.Reader, stdout io.Writer, args ...string) error {
	cmd := exec.CommandContext(ctx, c.Path, args...)
	cmd.Env = c.Env
	cmd.Stdin = stdin
	var errb bytes.Buffer
	if stdout == nil {
		stdout = &errb
	}
	cmd.Stdout = stdout
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if len(msg) > 2000 {
			msg = "…" + msg[len(msg)-2000:]
		}
		return fmt.Errorf("container %s: %w: %s", strings.Join(args[:min(2, len(args))], " "), err, msg)
	}
	return nil
}

func (c *CLI) out(ctx context.Context, args ...string) ([]byte, error) {
	var b bytes.Buffer
	err := c.cmd(ctx, nil, &b, args...)
	return b.Bytes(), err
}

func (c *CLI) ok(ctx context.Context, args ...string) bool {
	return c.cmd(ctx, nil, io.Discard, args...) == nil
}

func (c *CLI) SystemRunning(ctx context.Context) bool { return c.ok(ctx, "system", "status") }

func (c *CLI) SystemStart(ctx context.Context, appRoot string, installKernel bool) error {
	k := "--disable-kernel-install"
	if installKernel {
		k = "--enable-kernel-install"
	}
	// --app-root, because system start ignores CONTAINER_APP_ROOT.
	return c.cmd(ctx, nil, io.Discard, "system", "start", "--app-root", appRoot, k)
}

func (c *CLI) SystemStop(ctx context.Context) error {
	return c.cmd(ctx, nil, io.Discard, "system", "stop")
}

func (c *CLI) SetKernel(ctx context.Context, path string) error {
	return c.cmd(ctx, nil, io.Discard, "system", "kernel", "set", "--arch", "arm64", "--binary", path, "--force")
}

func (c *CLI) HasImage(ctx context.Context, ref string) bool {
	return c.ok(ctx, "image", "inspect", ref)
}

func (c *CLI) LoadImages(ctx context.Context, archive string) error {
	return c.cmd(ctx, nil, io.Discard, "image", "load", "-i", archive)
}

func (c *CLI) HasNetwork(ctx context.Context, name string) bool {
	return c.ok(ctx, "network", "inspect", name)
}

func (c *CLI) CreateNetwork(ctx context.Context, n Network) error {
	args := []string{"network", "create", "--internal"}
	if n.Subnet != "" {
		args = append(args, "--subnet", n.Subnet)
	}
	return c.cmd(ctx, nil, io.Discard, append(args, n.Name)...)
}

func (c *CLI) Volumes(ctx context.Context) (map[string]string, error) {
	b, err := c.out(ctx, "volume", "ls", "--format", "json")
	if err != nil {
		return nil, err
	}
	var vs []struct {
		ID            string `json:"id"`
		Configuration struct {
			Name   string `json:"name"`
			Source string `json:"source"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal(b, &vs); err != nil {
		return nil, fmt.Errorf("container volume ls: %w", err)
	}
	out := map[string]string{}
	for _, v := range vs {
		name := v.Configuration.Name
		if name == "" {
			name = v.ID
		}
		out[name] = v.Configuration.Source
	}
	return out, nil
}

func (c *CLI) CreateVolume(ctx context.Context, v Volume) error {
	args := []string{"volume", "create"}
	if v.Size != "" {
		args = append(args, "-s", v.Size)
	}
	return c.cmd(ctx, nil, io.Discard, append(args, v.Name)...)
}

func (c *CLI) List(ctx context.Context) ([]ContainerState, error) {
	b, err := c.out(ctx, "ls", "--all", "--format", "json")
	if err != nil {
		return nil, err
	}
	return parseList(b)
}

// parseList reads `container ls --format json`. The status is a plain state in some versions and an object with
// the state and networks (as `container inspect` prints it) in others.
func parseList(b []byte) ([]ContainerState, error) {
	type attachment struct {
		IPv4Address string `json:"ipv4Address"`
	}
	var raw []struct {
		ID            string `json:"id"`
		Configuration struct {
			ID string `json:"id"`
		} `json:"configuration"`
		Status   json.RawMessage `json:"status"`
		Networks []attachment    `json:"networks"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, fmt.Errorf("container ls: %w", err)
	}
	out := make([]ContainerState, 0, len(raw))
	for _, r := range raw {
		cs := ContainerState{Name: r.Configuration.ID}
		if cs.Name == "" {
			cs.Name = r.ID
		}
		nets := r.Networks
		var s string
		if json.Unmarshal(r.Status, &s) == nil {
			cs.State = s
		} else {
			var obj struct {
				State    string       `json:"state"`
				Networks []attachment `json:"networks"`
			}
			if json.Unmarshal(r.Status, &obj) == nil {
				cs.State = obj.State
				if len(obj.Networks) > 0 {
					nets = obj.Networks
				}
			}
		}
		if len(nets) > 0 {
			cs.IP, _, _ = strings.Cut(nets[0].IPv4Address, "/")
		}
		out = append(out, cs)
	}
	return out, nil
}

func (c *CLI) Run(ctx context.Context, ct Container) error {
	return c.cmd(ctx, nil, io.Discard, runArgs(ct)...)
}

func runArgs(ct Container) []string {
	args := []string{"run", "-d", "--progress", "none", "--name", ct.Name}
	if ct.Network != "" {
		args = append(args, "--network", ct.Network)
	}
	if ct.Memory != "" {
		args = append(args, "--memory", ct.Memory)
	}
	if ct.CPUs > 0 {
		args = append(args, "--cpus", strconv.Itoa(ct.CPUs))
	}
	if ct.ShmSize != "" {
		args = append(args, "--shm-size", ct.ShmSize)
	}
	for _, e := range ct.Env {
		args = append(args, "-e", e)
	}
	for _, m := range ct.Mounts {
		args = append(args, "-v", m)
	}
	for _, p := range ct.Publish {
		args = append(args, "-p", p)
	}
	return append(append(args, ct.Image), ct.Args...)
}

func (c *CLI) Stop(ctx context.Context, name string) error {
	// Postgres needs time to shut down cleanly; the default kills it after 5 s.
	return c.cmd(ctx, nil, io.Discard, "stop", "--time", "60", name)
}

func (c *CLI) Remove(ctx context.Context, name string) error {
	return c.cmd(ctx, nil, io.Discard, "rm", "--force", name)
}

func (c *CLI) Exec(ctx context.Context, name string, args []string, stdin io.Reader, stdout io.Writer) error {
	a := []string{"exec"}
	if stdin != nil {
		a = append(a, "-i")
	}
	a = append(append(a, name), args...)
	if stdout == nil {
		stdout = io.Discard
	}
	return c.cmd(ctx, stdin, stdout, a...)
}
