// Package containers runs a stack of Linux containers with Apple's container runtime, for apps that ship only as
// container images (Immich).
//
// The runtime registers its services in the caller's per-user launchd domain and only answers callers in that
// domain, so restockd, a system-domain daemon, can't drive it directly. Instead restockd runs itself in "containers"
// mode as a Background LaunchAgent in user/<its uid> (see Launcher). That agent owns the runtime: it starts it, loads
// the stocked images, runs the containers in order, watches them and stops everything when asked. restockd sends it
// the stack it wants over a Unix socket (see Client) and reads back its status.
package containers

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"
)

// Stack is the set of containers the agent keeps running. A nil stack means everything stopped, the runtime too.
type Stack struct {
	// Kernel is the guest kernel (vmlinux) to install before the first container runs, so boot never downloads one.
	// Empty lets the runtime install its default kernel, which needs the internet.
	Kernel string `json:"kernel,omitempty"`
	// Archives are OCI image archives to load when any of their images is missing.
	Archives []Archive `json:"archives,omitempty"`
	// Network is the internal network the containers share. Containers find each other by IP: the runtime's DNS
	// needs a root-installed resolver file.
	Network *Network `json:"network,omitempty"`
	// Volumes are named volumes (ext4 disk images in the app root) created when missing.
	Volumes []Volume `json:"volumes,omitempty"`
	// Containers run in order; each may refer to the IPs of the ones before it.
	Containers []Container `json:"containers"`
	// Probe is an HTTP URL that answers 2xx once the stack serves. The watchdog recreates the stack after
	// ProbeMisses failures in a row.
	Probe string `json:"probe,omitempty"`
	// StartTimeout bounds how long the probe may take to pass after the containers start (database migrations).
	StartTimeout Duration `json:"start_timeout,omitempty"`
}

// Archive is an image archive written by `container image save` or an OCI layout tar.
type Archive struct {
	Path   string   `json:"path"`
	Images []string `json:"images"`
}

// Network is an internal network, without a route off the Mac.
type Network struct {
	Name   string `json:"name"`
	Subnet string `json:"subnet,omitempty"`
}

// Volume is a named volume and its size, such as "20G".
type Volume struct {
	Name string `json:"name"`
	Size string `json:"size,omitempty"`
}

// Container is one `container run`.
type Container struct {
	Name  string `json:"name"`
	Image string `json:"image"`
	// Network is set by the agent to the stack's network.
	Network string `json:"network,omitempty"`
	// Env is KEY=value pairs. A value can contain {{ip:NAME}}, the IP of an earlier container on the network.
	Env []string `json:"env,omitempty"`
	// Mounts are "source:target" pairs: a host folder or a named volume.
	Mounts []string `json:"mounts,omitempty"`
	// Publish is a "host-ip:host-port:container-port" spec.
	Publish []string `json:"publish,omitempty"`
	Memory  string   `json:"memory,omitempty"`
	CPUs    int      `json:"cpus,omitempty"`
	ShmSize string   `json:"shm_size,omitempty"`
	// Args follow the image, replacing its command.
	Args []string `json:"args,omitempty"`
}

// Duration is a time.Duration that marshals as a string such as "10m0s".
type Duration time.Duration

func (d Duration) MarshalJSON() ([]byte, error) { return json.Marshal(time.Duration(d).String()) }

func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		var n int64
		if err2 := json.Unmarshal(b, &n); err2 != nil {
			return err
		}
		*d = Duration(n)
		return nil
	}
	v, err := time.ParseDuration(s)
	*d = Duration(v)
	return err
}

// Generation identifies a stack: the agent recreates the containers whenever it changes.
func (s *Stack) Generation() string {
	if s == nil {
		return ""
	}
	b, _ := json.Marshal(s)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// Agent states.
const (
	StateStopped  = "stopped"
	StateStarting = "starting"
	StateRunning  = "running"
	// StateUnhealthy is a running stack whose probe is failing; the watchdog recreates it after ProbeMisses.
	StateUnhealthy = "unhealthy"
	StateStopping  = "stopping"
	// StateWaitingForLogin is a runtime that won't start while nobody is logged in to the Mac. The agent keeps
	// retrying, so the stack starts when someone logs in.
	StateWaitingForLogin = "waiting_for_login"
	StateFailed          = "failed"
)

// Status is the agent's report.
type Status struct {
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
	// Generation is the stack generation the containers were started from.
	Generation string `json:"generation,omitempty"`
	// Wanted is the generation restockd asked for, or "" for stopped.
	Wanted     string           `json:"wanted,omitempty"`
	Since      time.Time        `json:"since"`
	Containers []ContainerState `json:"containers,omitempty"`
	// Session is launchd's name for the agent's session (Background, Aqua), useful when a start fails.
	Session string `json:"session,omitempty"`
	PID     int    `json:"pid,omitempty"`
}

// ContainerState is one container as the runtime last reported it.
type ContainerState struct {
	Name  string `json:"name"`
	State string `json:"state"`
	IP    string `json:"ip,omitempty"`
}

// ExecRequest runs a command in a container, for example pg_dump. Output and Input are files, so large dumps don't
// pass through the socket.
type ExecRequest struct {
	Container string   `json:"container"`
	Args      []string `json:"args"`
	// Output receives the command's standard output; it is written to Output+".partial" and renamed on success.
	Output string `json:"output,omitempty"`
	// Input is fed to the command's standard input.
	Input string `json:"input,omitempty"`
}

// VolumeCopy copies a named volume's disk image to or from Path. The stack must be stopped.
type VolumeCopy struct {
	Volume string `json:"volume"`
	Path   string `json:"path"`
}
