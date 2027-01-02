package podman

import (
	"os"
	"path/filepath"
	"testing"
)

// Use an invalid UID so fallback assertions never probe a real user's socket.
const testPodmanUID = -1

func TestPodmanSocketEnvConnectionURI(t *testing.T) {
	t.Setenv("CONTAINER_HOST", "unix:///run/user/1000/podman/podman.sock")
	got := currentPodmanSocketEnv().connectionURI()
	if got != "unix:///run/user/1000/podman/podman.sock" {
		t.Fatalf("connectionURI() = %q, want the CONTAINER_HOST endpoint", got)
	}
}

func TestPodmanSocketEnvConnectionURITrimsWhitespace(t *testing.T) {
	t.Setenv("CONTAINER_HOST", "  tcp://192.0.2.10:8080 ")
	if got := currentPodmanSocketEnv().connectionURI(); got != "tcp://192.0.2.10:8080" {
		t.Fatalf("connectionURI() = %q, want the trimmed CONTAINER_HOST endpoint", got)
	}
}

func TestPodmanSocketEnvSocketPathPrefersRootless(t *testing.T) {
	rootlessDir := t.TempDir()
	rootlessSocket := filepath.Join(rootlessDir, "podman", "podman.sock")
	if err := os.MkdirAll(filepath.Dir(rootlessSocket), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rootlessSocket, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	env := podmanSocketEnv{xdgRuntimeDir: rootlessDir, uid: testPodmanUID}
	if got := env.connectionURI(); got != "unix://"+rootlessSocket {
		t.Fatalf("connectionURI() = %q, want %q", got, "unix://"+rootlessSocket)
	}
	// A path in a different XDG_RUNTIME_DIR must not be used when the socket is absent.
	env.xdgRuntimeDir = filepath.Join(rootlessDir, "missing")
	if got := env.socketPath(); got != rootfulPodmanSocket {
		t.Fatalf("socketPath() = %q, want %q", got, rootfulPodmanSocket)
	}
}

func TestPodmanSocketEnvSocketPathIgnoresDirectory(t *testing.T) {
	rootlessDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(rootlessDir, "podman", "podman.sock"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := podmanSocketEnv{xdgRuntimeDir: rootlessDir, uid: testPodmanUID}
	if got := env.socketPath(); got != rootfulPodmanSocket {
		t.Fatalf("socketPath() = %q, want %q", got, rootfulPodmanSocket)
	}
}

func TestPodmanSocketEnvContainerHostUnix(t *testing.T) {
	env := podmanSocketEnv{
		containerHost: "unix:///var/run/custom/podman.sock",
		uid:           os.Getuid(),
	}
	if got := env.socketPath(); got != "/var/run/custom/podman.sock" {
		t.Fatalf("socketPath() = %q, want the CONTAINER_HOST unix socket", got)
	}
}

func TestPodmanSocketEnvRemoteContainerHost(t *testing.T) {
	env := podmanSocketEnv{
		containerHost: "ssh://core@node1/run/podman/podman.sock",
		uid:           testPodmanUID,
	}
	if got := env.connectionURI(); got != env.containerHost {
		t.Fatalf("connectionURI() = %q, want the CONTAINER_HOST endpoint", got)
	}
	// GetRuntimeSocket only reports local socket paths, so a remote endpoint leaves it at
	// the rootful default.
	if got := env.socketPath(); got != rootfulPodmanSocket {
		t.Fatalf("socketPath() = %q, want %q", got, rootfulPodmanSocket)
	}
}
