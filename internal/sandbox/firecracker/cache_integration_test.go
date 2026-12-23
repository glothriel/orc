//go:build integration && linux

package firecracker_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/sandbox/firecracker"
	"orc/internal/sandbox/firecracker/fctest"
)

// cacheVM is a driver with a cache pool on a real VM.
type cacheVM struct {
	t    *testing.T
	ctx  context.Context
	d    *firecracker.Driver
	root string
}

func newCacheVM(t *testing.T) *cacheVM {
	t.Helper()
	art := fctest.Setup(t)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	t.Cleanup(cancel)
	dir := fctest.ShortDir(t)
	v := &cacheVM{t: t, ctx: ctx, root: filepath.Join(dir, "root")}
	v.d = firecracker.New(firecracker.Config{
		RootfsDir: art.Rootfs, BootDir: art.Boot, Runner: fctest.Runner,
		Root: v.root, Sockets: filepath.Join(dir, "s"),
		CacheSizeGiB: 1, CacheMaxTotalGiB: 4,
	})
	_, err := v.d.Recover(ctx)
	require.NoError(t, err)
	return v
}

func (v *cacheVM) create(id string, caches ...core.CacheMount) core.Sandbox {
	v.t.Helper()
	sb, err := v.d.Create(v.ctx, core.SandboxSpec{ID: id, Caches: caches})
	require.NoError(v.t, err)
	v.t.Cleanup(func() { _ = sb.Destroy(context.Background()) })
	return sb
}

func (v *cacheVM) run(sb core.Sandbox, script string) string {
	v.t.Helper()
	var out bytes.Buffer
	code, err := sb.Exec(v.ctx, core.SandboxExec{Args: []string{"bash", "-c", script}, Stdout: &out, Stderr: &out})
	require.NoError(v.t, err, out.String())
	require.Equal(v.t, 0, code, out.String())
	return out.String()
}

func (v *cacheVM) pool() []string {
	entries, _ := os.ReadDir(filepath.Join(v.root, "cache-pool"))
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// TestCacheReuse: a disk written as the build user in one sandbox is
// returned at release and found by the next sandbox; roots are owned by the
// build user, lost+found is absent and the parents of a /home/orc path belong
// to the build user.
// flock <lock> go test -tags integration -run Cache -v ./internal/sandbox/firecracker/
func TestCacheReuse(t *testing.T) {
	v := newCacheVM(t)
	home := core.CacheMount{Name: "cargo", Path: "/home/orc/.cargo/registry"}
	sb := v.create("cache-a", home, core.CacheMount{Name: "other", Path: "~/other"})
	out := v.run(sb, `set -e
stat -c '%u %n' /cache/cargo /cache/other /home/orc/.cargo /home/orc/.cargo/registry
ls -A /cache/cargo /cache/other | grep -c lost+found || true
echo warm > /home/orc/.cargo/registry/data
awk '$5 == "/home/orc/.cargo/registry" { print $3 }' /proc/self/mountinfo; awk '$5 == "/cache/other" { print $3 }' /proc/self/mountinfo`)
	t.Log(out)
	for _, want := range []string{"1000 /cache/cargo", "1000 /cache/other", "1000 /home/orc/.cargo\n", "1000 /home/orc/.cargo/registry", "\n0\n", "\n254:32\n254:48\n"} {
		require.Contains(t, out, want)
	}
	require.NoError(t, sb.(core.CacheReleaser).ReleaseCaches(v.ctx, true))
	require.NoError(t, sb.Destroy(v.ctx))
	idle := 0
	for _, n := range v.pool() {
		if strings.HasSuffix(n, ".idle") {
			idle++
		}
	}
	require.Equal(t, 2, idle, "both disks returned: %v", v.pool())

	sb2 := v.create("cache-b", home)
	require.Equal(t, "warm\n", v.run(sb2, `cat /home/orc/.cargo/registry/data`))
	require.NoError(t, sb2.(core.CacheReleaser).ReleaseCaches(v.ctx, false))
	pool := v.pool()
	require.Len(t, pool, 1, "a failed run discards the disk it held; the idle one of another name stays: %v", pool)
	require.True(t, strings.HasPrefix(pool[0], "other.") && strings.HasSuffix(pool[0], ".idle"), "%v", pool)
}

// TestCacheFullDiscard: a disk filled above 80 % is discarded at release, one
// below is returned.
func TestCacheFullDiscard(t *testing.T) {
	v := newCacheVM(t)
	sb := v.create("cache-full", core.CacheMount{Name: "big", Path: "/srv/big"}, core.CacheMount{Name: "small", Path: "/srv/small"})
	v.run(sb, `set -e; fallocate -l 900M /cache/big/blob; fallocate -l 100M /cache/small/blob; sync`)
	require.NoError(t, sb.(core.CacheReleaser).ReleaseCaches(v.ctx, true))
	names := v.pool()
	require.Len(t, names, 1, "%v", names)
	require.True(t, strings.HasPrefix(names[0], "small.") && strings.HasSuffix(names[0], ".idle"), "%v", names)
}

// TestCacheSwitch: a cache added to a sandbox is attached by a cold restart;
// the old data and the files outside the caches stay.
func TestCacheSwitch(t *testing.T) {
	v := newCacheVM(t)
	sb := v.create("cache-sw", core.CacheMount{Name: "first", Path: "/srv/first"})
	v.run(sb, `echo one > /srv/first/f; echo home > /home/orc/marker; echo proc > /tmp/volatile`)
	sw := sb.(core.CacheSwitcher)
	require.Error(t, sw.SwitchCaches(v.ctx, []core.CacheMount{{Name: "first", Path: "/srv/elsewhere"}}), "another absolute path")
	require.NoError(t, sw.SwitchCaches(v.ctx, []core.CacheMount{{Name: "first", Path: "/srv/first"}, {Name: "second", Path: "/srv/second"}}))
	require.Equal(t, []core.CacheMount{{Name: "first", Path: "/srv/first"}, {Name: "second", Path: "/srv/second"}}, sw.Caches())
	require.NoError(t, sb.(core.Sleeper).Wake(v.ctx))
	out := v.run(sb, `set -e; cat /srv/first/f; cat /home/orc/marker; test ! -e /tmp/volatile; for p in /srv/first /srv/second; do awk -v p=$p '$5 == p { print $3 }' /proc/self/mountinfo; done; echo two > /srv/second/f`)
	t.Log(out)
	require.Equal(t, "one\nhome\n254:32\n254:48\n", out)
	require.NoError(t, sb.(core.CacheReleaser).ReleaseCaches(v.ctx, true))
	require.Len(t, v.pool(), 2)
}
