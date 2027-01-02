package podman

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// This file carries no build tags so the socket resolution logic stays unit-testable on every
// platform; the rest of the package is only built with the `linux && podman` tags.

const (
	// rootfulPodmanSocket is the API socket of the system (rootful) Podman service.
	rootfulPodmanSocket = "/run/podman/podman.sock"
	// containerHostEnv overrides the Podman endpoint, mirroring Podman's own environment
	// variable of the same name.
	containerHostEnv = "CONTAINER_HOST"
)

// podmanSocketEnv is the subset of the process environment that influences socket
// resolution.
type podmanSocketEnv struct {
	containerHost string
	xdgRuntimeDir string
	uid           int
}

// currentPodmanSocketEnv reads the Podman socket related environment of the current process.
func currentPodmanSocketEnv() podmanSocketEnv {
	return podmanSocketEnv{
		containerHost: os.Getenv(containerHostEnv),
		xdgRuntimeDir: os.Getenv("XDG_RUNTIME_DIR"),
		uid:           os.Getuid(),
	}
}

// rootlessSocketCandidates lists the rootless Podman socket locations that are probed in
// order. Rootless Podman places its service socket in the user's runtime directory, which
// is $XDG_RUNTIME_DIR, and falls back to /run/user/<uid> when the variable is not exported to
// the current process (for example under sudo or from a service manager).
func (e podmanSocketEnv) rootlessSocketCandidates() []string {
	candidates := make([]string, 0, 2)
	if e.xdgRuntimeDir != "" {
		candidates = append(candidates, filepath.Join(e.xdgRuntimeDir, "podman", "podman.sock"))
	}
	candidates = append(
		candidates,
		filepath.Join("/run/user", strconv.Itoa(e.uid), "podman", "podman.sock"),
	)
	return candidates
}

// socketPath resolves the local Podman API socket path. An explicit unix:// endpoint in
// CONTAINER_HOST wins; otherwise the first existing rootless socket is used and the rootful
// default is returned as a fallback.
func (e podmanSocketEnv) socketPath() string {
	if path, ok := e.containerHostUnixPath(); ok {
		return path
	}
	for _, candidate := range e.rootlessSocketCandidates() {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
	}
	return rootfulPodmanSocket
}

// connectionURI returns the URI handed to the Podman bindings. CONTAINER_HOST may select any
// endpoint Podman supports (unix://, tcp:// or ssh://); without it the resolved local socket
// is used in the three-slash unix URI form that bindings.NewConnection expects.
func (e podmanSocketEnv) connectionURI() string {
	if host := strings.TrimSpace(e.containerHost); host != "" {
		return host
	}
	return "unix://" + e.socketPath()
}

// containerHostUnixPath returns the filesystem path of a unix:// CONTAINER_HOST endpoint.
func (e podmanSocketEnv) containerHostUnixPath() (string, bool) {
	host := strings.TrimSpace(e.containerHost)
	if !strings.HasPrefix(host, "unix://") {
		return "", false
	}
	path := strings.TrimPrefix(host, "unix://")
	if path == "" {
		return "", false
	}
	return path, true
}
