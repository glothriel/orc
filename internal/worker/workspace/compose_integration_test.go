//go:build integration && linux

package workspace

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/sandbox/firecracker"
	"orc/internal/sandbox/firecracker/fctest"
)

// TestComposeCache: a Compose service bind-mounts the worktree and writes a
// cached directory inside it (a relative cache `.cargo/registry`, next to the
// tracked .cargo/config.toml). A second sandbox with a fresh worktree sees
// the data and the tracked file is unchanged.
//
//	flock <lock> go test -tags integration -run TestComposeCache -v -count=1 ./internal/worker/workspace/
func TestComposeCache(t *testing.T) {
	art := fctest.Setup(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	dir := fctest.ShortDir(t)
	d := firecracker.New(firecracker.Config{
		RootfsDir: art.Rootfs, BootDir: art.Boot, Runner: fctest.Runner,
		Root: filepath.Join(dir, "root"), Sockets: filepath.Join(dir, "s"),
		CacheSizeGiB: 1, CacheMaxTotalGiB: 4,
	})
	_, err := d.Recover(ctx)
	require.NoError(t, err)
	mounts := []core.CacheMount{{Name: "cargo", Path: ".cargo/registry"}}
	caches := map[string]string{"cargo": ".cargo/registry"}

	// session runs one sandbox over a fresh worktree and returns the output of script.
	session := func(id, script string) (core.Sandbox, string) {
		t.Helper()
		sb, err := d.Create(ctx, core.SandboxSpec{ID: id, Caches: mounts})
		require.NoError(t, err)
		t.Cleanup(func() { _ = sb.Destroy(context.Background()) })
		ex := sandboxExec{sb}
		sh := func(s string) string {
			t.Helper()
			res, err := ex.Run(ctx, core.ExecSpec{Command: "bash", Args: []string{"-c", s}})
			require.NoError(t, err)
			require.Equal(t, 0, res.ExitCode, res.Stdout+res.Stderr)
			return res.Stdout
		}
		sh(`set -e; rm -rf /home/orc/wt; mkdir -p /home/orc/wt/.cargo && cd /home/orc/wt && git init -q
printf '[build]\njobs = 2\n' > .cargo/config.toml
git add .cargo/config.toml && git -c user.name=t -c user.email=t@t commit -qm init`)
		require.NoError(t, mountCaches(ctx, ex, caches, "/home/orc/wt", "org__repo", false, true))
		return sb, sh(script)
	}

	compose := `set -e
cd /home/orc/wt
cat > compose.yaml <<'YAML'
services:
  build:
    image: busybox
    working_dir: /work
    volumes:
      - ./:/work
    command: sh -c 'cat .cargo/registry/data 2>/dev/null || true; echo from-compose >> .cargo/registry/data; cat .cargo/config.toml'
YAML
docker compose run --rm build
sha256sum .cargo/config.toml
echo "data: $(paste -sd, .cargo/registry/data)"
echo "awk: $(awk '$5=="/home/orc/wt/.cargo/registry"' /proc/self/mountinfo | wc -l)"
echo "tracked changes: $(git status --porcelain --untracked-files=no | wc -l)"`
	sb, out := session("compose-a", compose)
	t.Log(out)
	require.Contains(t, out, "data: from-compose\n")
	require.NoError(t, unmountCaches(ctx, sandboxExec{sb}, "/home/orc/wt"))
	require.NoError(t, sb.(core.CacheReleaser).ReleaseCaches(ctx, true))
	require.NoError(t, sb.Destroy(ctx))

	sb2, out2 := session("compose-b", compose)
	t.Log(out2)
	// service B printed what service A wrote, then appended a second line
	require.Contains(t, out2, "from-compose\n[build]", "the second sandbox sees the cached data")
	require.Contains(t, out2, "data: from-compose,from-compose\n")
	require.Contains(t, out2, "tracked changes: 0\n", "the tracked file is unchanged")
	require.Contains(t, out2, "7af9ec6837490d1ca073d1db582eab96aff336a76a7fff3236d3dbad3bdd3756  .cargo/config.toml")
	require.NoError(t, unmountCaches(ctx, sandboxExec{sb2}, "/home/orc/wt"))
}
