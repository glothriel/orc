package firecracker

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

// execSandbox is a core.Sandbox whose Exec calls a function.
type execSandbox struct {
	core.Sandbox
	calls [][]string
	run   func(ctx context.Context, script string, args []string) (out string, code int, err error)
}

func (e *execSandbox) Exec(ctx context.Context, x core.SandboxExec) (int, error) {
	e.calls = append(e.calls, x.Args)
	out, code, err := e.run(ctx, x.Args[4], x.Args[6:])
	if x.Stdout != nil {
		_, _ = io.WriteString(x.Stdout, out)
	}
	if code != 0 && x.Stderr != nil {
		_, _ = io.WriteString(x.Stderr, "boom")
	}
	return code, err
}

func dockerCaches() []core.CacheMount {
	return []core.CacheMount{{Name: "docker", Path: dockerCachePath}, {Name: "cargo", Path: "~/.cargo"}}
}

func TestDockerCleanupSuccess(t *testing.T) {
	sb := &execSandbox{run: func(context.Context, string, []string) (string, int, error) { return "", 0, nil }}
	require.NoError(t, dockerCleanup(context.Background(), sb, dockerCaches()))
	var scripts []string
	for _, c := range sb.calls {
		require.Equal(t, []string{"sudo", "-n", "sh", "-c"}, c[:4])
		scripts = append(scripts, c[4])
	}
	require.Len(t, scripts, 7)
	require.Contains(t, scripts[0], "docker rm -f")
	require.Contains(t, scripts[1], "network prune")
	require.Contains(t, scripts[2], "volume prune")
	require.Contains(t, scripts[3], "image prune")
	require.Equal(t, "docker ps -aq", scripts[4])
	require.Contains(t, scripts[5], "pkill -TERM -x dockerd")
	require.Contains(t, scripts[6], "local-kv.db")
	require.Equal(t, "/cache/docker", sb.calls[6][6])
}

func TestDockerCleanupNoDockerCache(t *testing.T) {
	sb := &execSandbox{run: func(context.Context, string, []string) (string, int, error) { t.Fatal("exec"); return "", 0, nil }}
	require.NoError(t, dockerCleanup(context.Background(), sb, []core.CacheMount{{Name: "cargo", Path: "~/.cargo"}}))
}

func TestDockerCleanupFailures(t *testing.T) {
	tests := map[string]struct {
		run  func(ctx context.Context, script string, args []string) (string, int, error)
		want string
	}{
		"leftover container": {func(_ context.Context, s string, _ []string) (string, int, error) {
			if s == "docker ps -aq" {
				return "abc\ndef\n", 0, nil
			}
			return "", 0, nil
		}, "containers left after removal: abc def"},
		"prune failure": {func(_ context.Context, s string, _ []string) (string, int, error) {
			if strings.Contains(s, "volume prune") {
				return "", 1, nil
			}
			return "", 0, nil
		}, "prune volumes: exit code 1: boom"},
		"sweep failure": {func(_ context.Context, s string, _ []string) (string, int, error) {
			if strings.Contains(s, "local-kv.db") {
				return "", 1, nil
			}
			return "", 0, nil
		}, "sweep: exit code 1"},
		"exec error": {func(context.Context, string, []string) (string, int, error) {
			return "", 0, errors.New("vsock closed")
		}, "vsock closed"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			err := dockerCleanup(context.Background(), &execSandbox{run: tc.run}, dockerCaches())
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestDockerCleanupTimeout(t *testing.T) {
	sb := &execSandbox{run: func(ctx context.Context, _ string, _ []string) (string, int, error) {
		dl, ok := ctx.Deadline()
		require.True(t, ok, "the cleanup has a deadline")
		require.LessOrEqual(t, time.Until(dl), dockerCleanTimeout)
		return "", 0, context.DeadlineExceeded
	}}
	require.ErrorIs(t, dockerCleanup(context.Background(), sb, dockerCaches()), context.DeadlineExceeded)
}

// TestDockerSweepScript runs the sweep on a made-up store: workload state is
// gone, layers and BuildKit cache stay.
func TestDockerSweepScript(t *testing.T) {
	root := t.TempDir()
	files := map[string]bool{ // path -> kept
		"containers/abc/config.v2.json":                              false,
		"volumes/vol/_data/x":                                        false,
		"volumes/metadata.db":                                        false,
		"network/files/local-kv.db":                                  false,
		"containerd/daemon/io.containerd.runtime.v2.task/moby/c1/id": false,
		"containerd/daemon/io.containerd.content.v1.content/blobs/a": true,
		"containerd/daemon/io.containerd.snapshotter.v1.overlayfs/s": true,
		"containerd/daemon/io.containerd.metadata.v1.bolt/meta.db":   true,
		"buildkit/cache.db":                                          true,
		"image/overlay2/repositories.json":                           true,
		"tmp/x":                                                      false,
	}
	for p := range files {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(root, p)), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(root, p), []byte("x"), 0o600))
	}
	out, err := exec.Command("sh", "-c", dockerSweepScript, "sh", root).CombinedOutput()
	require.NoError(t, err, string(out))
	for p, kept := range files {
		_, err := os.Stat(filepath.Join(root, p))
		if kept {
			require.NoError(t, err, p)
		} else {
			require.True(t, os.IsNotExist(err), p)
		}
	}
	for _, d := range []string{"containers", "volumes"} {
		require.DirExists(t, filepath.Join(root, d))
	}
}
