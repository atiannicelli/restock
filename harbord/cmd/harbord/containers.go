package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/atiannicelli/snug-harbor/harbord/internal/containers"
)

// containersCmd implements "harbord containers": the agent that runs Apple's container runtime and the container
// stacks for harbord, as a LaunchAgent in the Background session of harbord's user. See internal/containers.
func containersCmd(args []string) int {
	fs := flag.NewFlagSet("containers", flag.ContinueOnError)
	runDir := fs.String("run-dir", "", "folder for the agent's socket and wanted stack")
	appRoot := fs.String("app-root", "", "the container runtime's state folder")
	bin := fs.String("container", "/usr/local/bin/container", "Apple's container CLI")
	if fs.Parse(args) != nil {
		return 2
	}
	if *runDir == "" || *appRoot == "" {
		fmt.Fprintln(os.Stderr, "usage: harbord containers --run-dir DIR --app-root DIR [--container PATH]")
		return 2
	}
	for _, d := range []string{*runDir, *appRoot} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			fmt.Fprintln(os.Stderr, "harbord containers:", err)
			return 1
		}
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil)).With("component", "containers")
	session := containers.ManagerName()
	log.Info("containers agent starting", "uid", os.Getuid(), "session", session, "app_root", *appRoot)
	env := append(os.Environ(), "CONTAINER_APP_ROOT="+*appRoot)
	if os.Getenv("HOME") == "" || os.Getenv("HOME") == "/var/empty" {
		env = append(env, "HOME="+*appRoot)
	}
	a := containers.NewAgent(containers.AgentOptions{
		Runtime:   &containers.CLI{Path: *bin, Env: env},
		AppRoot:   *appRoot,
		StackFile: filepath.Join(*runDir, "stack.json"),
		Log:       log,
		Session:   session,
	})
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := a.Serve(ctx, filepath.Join(*runDir, containers.SocketName)); err != nil {
		log.Error("containers agent stopped", "err", err)
		return 1
	}
	log.Info("containers agent stopped")
	return 0
}
