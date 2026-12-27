package docker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	containerTypes "github.com/docker/docker/api/types/container"
	dockerC "github.com/docker/docker/client"
)

// TestContainerIsGone covers the daemon answers to a container removal that decide whether the
// netns symlink of the container is removed along with it.
func TestContainerIsGone(t *testing.T) {
	tests := map[string]struct {
		status  int
		message string
		want    bool
	}{
		"removed": {
			status: http.StatusNoContent,
			want:   true,
		},
		"no such container": {
			status:  http.StatusNotFound,
			message: "No such container: clab-lab-n1",
			want:    true,
		},
		"auto-remove already in progress": {
			status:  http.StatusConflict,
			message: "removal of container clab-lab-n1 is already in progress",
			want:    true,
		},
		"still running": {
			status: http.StatusConflict,
			message: `cannot remove container "/clab-lab-n1": container is running: ` +
				"stop the container before removing or force remove",
			want: false,
		},
		"daemon error": {
			status:  http.StatusInternalServerError,
			message: "driver failed to remove the root filesystem",
			want:    false,
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(
				http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(tc.status)

					if tc.message != "" {
						_ = json.NewEncoder(w).Encode(map[string]string{"message": tc.message})
					}
				}),
			)
			defer srv.Close()

			cli, err := dockerC.NewClientWithOpts(
				dockerC.WithHost(srv.URL),
				dockerC.WithVersion("1.43"),
			)
			if err != nil {
				t.Fatal(err)
			}
			defer cli.Close()

			err = cli.ContainerRemove(
				context.Background(),
				"clab-lab-n1",
				containerTypes.RemoveOptions{},
			)
			if got := containerIsGone(err); got != tc.want {
				t.Fatalf("containerIsGone(%v) = %v, want %v", err, got, tc.want)
			}
		})
	}
}
