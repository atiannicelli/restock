package containers

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Launcher runs the agent as a LaunchAgent in the Background session of user/<UID>, the per-user launchd domain a
// role account has without logging in. restockd, a system daemon running as that user, can bootstrap it without
// root.
type Launcher struct {
	Label string
	// Program and Args are the agent's command line.
	Program string
	Args    []string
	// Plist is where the job's plist is written.
	Plist string
	// Log receives the agent's stdout and stderr.
	Log string
	Env map[string]string
	UID int
	// Run runs launchctl. By default, os/exec.
	Run func(ctx context.Context, name string, args ...string) ([]byte, error)
}

func (l *Launcher) run(ctx context.Context, args ...string) ([]byte, error) {
	if l.Run != nil {
		return l.Run(ctx, "/bin/launchctl", args...)
	}
	return exec.CommandContext(ctx, "/bin/launchctl", args...).CombinedOutput()
}

func (l *Launcher) domain() string  { return "user/" + strconv.Itoa(l.UID) }
func (l *Launcher) service() string { return l.domain() + "/" + l.Label }

// PlistBytes is the job's plist.
func (l *Launcher) PlistBytes() []byte {
	var b bytes.Buffer
	esc := func(s string) string {
		var e bytes.Buffer
		_ = xml.EscapeText(&e, []byte(s))
		return e.String()
	}
	str := func(s string) { fmt.Fprintf(&b, "\t<string>%s</string>\n", esc(s)) }
	key := func(k string) { fmt.Fprintf(&b, "\t<key>%s</key>\n", esc(k)) }
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
`)
	key("Label")
	str(l.Label)
	key("ProgramArguments")
	b.WriteString("\t<array>\n")
	for _, a := range append([]string{l.Program}, l.Args...) {
		fmt.Fprintf(&b, "\t\t<string>%s</string>\n", esc(a))
	}
	b.WriteString("\t</array>\n")
	key("LimitLoadToSessionType")
	str("Background")
	key("RunAtLoad")
	b.WriteString("\t<true/>\n")
	// Relaunch after a crash, not after a clean exit (bootout).
	key("KeepAlive")
	b.WriteString("\t<dict>\n\t\t<key>SuccessfulExit</key>\n\t\t<false/>\n\t</dict>\n")
	key("ThrottleInterval")
	b.WriteString("\t<integer>15</integer>\n")
	// Time to stop Postgres cleanly when launchd stops the agent.
	key("ExitTimeOut")
	b.WriteString("\t<integer>150</integer>\n")
	if l.Log != "" {
		key("StandardOutPath")
		str(l.Log)
		key("StandardErrorPath")
		str(l.Log)
	}
	if len(l.Env) > 0 {
		key("EnvironmentVariables")
		b.WriteString("\t<dict>\n")
		keys := make([]string, 0, len(l.Env))
		for k := range l.Env {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			fmt.Fprintf(&b, "\t\t<key>%s</key>\n\t\t<string>%s</string>\n", esc(k), esc(l.Env[k]))
		}
		b.WriteString("\t</dict>\n")
	}
	b.WriteString("</dict>\n</plist>\n")
	return b.Bytes()
}

// Loaded reports whether the job is in the domain.
func (l *Launcher) Loaded(ctx context.Context) bool {
	_, err := l.run(ctx, "print", l.service())
	return err == nil
}

// Ensure writes the plist and bootstraps the job, replacing a loaded job whose plist changed (a new restockd).
func (l *Launcher) Ensure(ctx context.Context) error {
	want := l.PlistBytes()
	have, _ := os.ReadFile(l.Plist)
	loaded := l.Loaded(ctx)
	if loaded && bytes.Equal(have, want) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(l.Plist), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(l.Plist, want, 0o600); err != nil {
		return err
	}
	if loaded {
		if err := l.bootout(ctx); err != nil {
			return err
		}
	}
	var out []byte
	var err error
	// A job just booted out can take a moment to leave the domain.
	for i := range 5 {
		if out, err = l.run(ctx, "bootstrap", l.domain(), l.Plist); err == nil {
			return nil
		}
		if i < 4 {
			time.Sleep(time.Second)
		}
	}
	return fmt.Errorf("launchctl bootstrap %s: %v: %s", l.domain(), err, strings.TrimSpace(string(out)))
}

func (l *Launcher) bootout(ctx context.Context) error {
	out, err := l.run(ctx, "bootout", l.service())
	if err != nil && l.Loaded(ctx) {
		return fmt.Errorf("launchctl bootout %s: %v: %s", l.service(), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Remove stops the job, which stops the stack and the runtime, and deletes its plist.
func (l *Launcher) Remove(ctx context.Context) error {
	if l.Loaded(ctx) {
		if err := l.bootout(ctx); err != nil {
			return err
		}
	}
	if err := os.Remove(l.Plist); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// ManagerName is launchd's name for the calling process's session: System, Background or Aqua.
func ManagerName() string {
	out, err := exec.Command("/bin/launchctl", "managername").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
