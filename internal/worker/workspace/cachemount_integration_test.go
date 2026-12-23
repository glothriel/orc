//go:build integration && linux

package workspace

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/sandbox/firecracker"
	"orc/internal/sandbox/firecracker/fctest"
)

// sandboxExec runs commands in a real sandbox as the build user.
type sandboxExec struct{ sb core.Sandbox }

func (s sandboxExec) Run(ctx context.Context, spec core.ExecSpec) (core.ExecResult, error) {
	args := append([]string{spec.Command}, spec.Args...)
	if spec.Shell {
		args = []string{"bash", "-lc", spec.Command}
	}
	var out, errb bytes.Buffer
	code, err := s.sb.Exec(ctx, core.SandboxExec{Args: args, Dir: spec.Dir, Stdout: &out, Stderr: &errb})
	return core.ExecResult{ExitCode: code, Stdout: out.String(), Stderr: errb.String()}, err
}

// TestCacheMountsOnRealVM: a ~ and a relative cache are bound into the
// guest, a cold restart (a cache switch) loses the mounts and the next mount
// restores them with the data; cleaning the worktree unmounts first and
// leaves the cached data on /cache/<name>.
//
//	go test -tags integration -run TestCacheMountsOnRealVM -v -count=1 ./internal/worker/workspace/
func TestCacheMountsOnRealVM(t *testing.T) {
	art := fctest.Setup(t)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	dir := fctest.ShortDir(t)
	d := firecracker.New(firecracker.Config{
		RootfsDir: art.Rootfs, BootDir: art.Boot, Runner: fctest.Runner,
		Root: filepath.Join(dir, "root"), Sockets: filepath.Join(dir, "s"),
		CacheSizeGiB: 1, CacheMaxTotalGiB: 4,
	})
	_, err := d.Recover(ctx)
	require.NoError(t, err)
	// no absolute path: the guest mounts the disks at /cache/<name> only
	sb, err := d.Create(ctx, core.SandboxSpec{ID: "ws-cache", Caches: []core.CacheMount{{Name: "home", Path: "~/.hc"}, {Name: "target", Path: "target"}}})
	require.NoError(t, err)
	defer func() { _ = sb.Destroy(context.Background()) }()
	ex := sandboxExec{sb}
	sh := func(script string) string {
		t.Helper()
		res, err := ex.Run(ctx, core.ExecSpec{Command: "sh", Args: []string{"-c", script}})
		require.NoError(t, err)
		require.Equal(t, 0, res.ExitCode, res.Stdout+res.Stderr)
		return res.Stdout
	}
	caches := map[string]string{"home": "~/.hc", "target": "target"}
	sh(`mkdir -p /home/orc/wt && cd /home/orc/wt && git init -q`)
	require.NoError(t, mountCaches(ctx, ex, caches, "/home/orc/wt", "org__repo", false, true))
	require.NoError(t, mountCaches(ctx, ex, caches, "/home/orc/wt", "org__repo", false, true), "idempotent")
	sh(`echo t1 > /home/orc/wt/target/data; echo h1 > /home/orc/.hc/data; test "$(stat -c %u /home/orc/wt/target)" = 1000`)
	require.Equal(t, "1\n", sh(`awk '$5=="/home/orc/wt/target"' /proc/self/mountinfo | wc -l`))

	// a cache switch restarts the sandbox cold: the mounts are gone
	sw := sb.(core.CacheSwitcher)
	require.NoError(t, sw.SwitchCaches(ctx, []core.CacheMount{{Name: "home", Path: "~/.hc"}, {Name: "target", Path: "target"}, {Name: "extra", Path: "~/.x"}}))
	require.NoError(t, sb.(core.Sleeper).Wake(ctx))
	require.Equal(t, "0\n", sh(`awk '$5=="/home/orc/wt/target"' /proc/self/mountinfo | wc -l`), "the restart lost the mount")
	require.NoError(t, mountCaches(ctx, ex, caches, "/home/orc/wt", "org__repo", false, true))
	require.Equal(t, "t1\nh1\n", sh(`cat /home/orc/wt/target/data /home/orc/.hc/data`))

	// cleaning the worktree: unmount, then remove; the data stays on the disk
	require.NoError(t, unmountCaches(ctx, ex, "/home/orc/wt"))
	require.Equal(t, "0\n", sh(`awk '$5=="/home/orc/wt/target"' /proc/self/mountinfo | wc -l`))
	sh(`rm -rf /home/orc/wt`)
	require.Equal(t, "t1\n", sh(`cat /cache/target/data`))
}
