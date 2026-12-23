//go:build linux

package firecracker

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

// cacheFixture is a driver with a pool over a fake docker command and a fake
// guest: docker records its calls and keeps "running" as a file; the guest
// answers pings and runs guest(args) for a command.
type cacheFixture struct {
	t     *testing.T
	dir   string
	root  string
	socks string
	d     *Driver
	guest func(args []string) (stdout string, code int)
	mu    sync.Mutex
	execs [][]string
}

func newCacheFixture(t *testing.T, sizeGiB, maxGiB int) *cacheFixture {
	t.Helper()
	dir := t.TempDir()
	f := &cacheFixture{t: t, dir: dir, root: filepath.Join(dir, "root"), socks: filepath.Join(dir, "s")}
	docker := filepath.Join(dir, "docker")
	script := `#!/bin/sh
echo "$*" >> ` + dir + `/calls
case "$1" in
inspect) if [ -e ` + dir + `/running ]; then echo true; else echo false; exit 1; fi ;;
run) if [ -e ` + dir + `/runfail ]; then echo "no kvm"; exit 1; fi; touch ` + dir + `/running ;;
rm) rm -f ` + dir + `/running ;;
esac
`
	require.NoError(t, os.WriteFile(docker, []byte(script), 0o700)) //nolint:gosec // test script
	f.d = New(Config{
		Root: f.root, Sockets: f.socks, Docker: docker, RootfsDir: dir, BootDir: dir, Runner: "runner",
		BootTimeout: 2 * time.Second, CacheSizeGiB: sizeGiB, CacheMaxTotalGiB: maxGiB,
		FreeDisk: func(string) (uint64, uint64, error) { return 1 << 40, 1 << 41, nil },
	})
	f.guest = func([]string) (string, int) { return "", 0 }
	_, err := f.d.Recover(context.Background())
	require.NoError(t, err)
	return f
}

func (f *cacheFixture) running() bool {
	_, err := os.Stat(filepath.Join(f.dir, "running"))
	return err == nil
}

func (f *cacheFixture) calls() string {
	b, _ := os.ReadFile(filepath.Join(f.dir, "calls"))
	return string(b)
}

// serve plays the vsock socket of the sandbox id: Firecracker makes it when
// the VM runs and Wake removes the stale one, so it appears with the fake VM.
func (f *cacheFixture) serve(id string) {
	f.t.Helper()
	path := filepath.Join(f.socks, id, vsockName)
	stop := make(chan struct{})
	f.t.Cleanup(func() { close(stop) })
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
			}
			if _, err := os.Stat(path); err == nil || !f.running() {
				continue
			}
			lis, err := net.Listen("unix", path)
			if err != nil {
				continue
			}
			go f.accept(lis, stop)
		}
	}()
}

func (f *cacheFixture) accept(lis net.Listener, stop chan struct{}) {
	go func() { <-stop; _ = lis.Close() }()
	for {
		c, err := lis.Accept()
		if err != nil {
			return
		}
		go func() {
			defer func() { _ = c.Close() }()
			br := bufio.NewReader(c)
			if line, _ := br.ReadString('\n'); line != fmt.Sprintf("CONNECT %d\n", execPort) {
				return
			}
			_, _ = c.Write([]byte("OK 1\n"))
			line, _ := br.ReadBytes('\n')
			var req execRequest
			if json.Unmarshal(line, &req) != nil {
				return
			}
			var out string
			var code int
			if len(req.Args) > 0 {
				f.mu.Lock()
				f.execs = append(f.execs, req.Args)
				f.mu.Unlock()
				out, code = f.guest(req.Args)
			}
			_ = writeFrame(c, frameStdout, []byte(out))
			var exit [4]byte
			binary.BigEndian.PutUint32(exit[:], uint32(code)) //nolint:gosec // a small code
			_ = writeFrame(c, frameExit, exit[:])
		}()
	}
}

func (f *cacheFixture) create(id string, caches ...core.CacheMount) *sandbox {
	f.t.Helper()
	f.serve(id)
	sb, err := f.d.Create(context.Background(), core.SandboxSpec{ID: id, Caches: caches})
	require.NoError(f.t, err)
	return sb.(*sandbox)
}

func (f *cacheFixture) pool() []string {
	entries, _ := os.ReadDir(filepath.Join(f.root, cachePoolDir))
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names
}

func (f *cacheFixture) config(id string) vmConfig {
	f.t.Helper()
	b, err := os.ReadFile(filepath.Join(f.root, id, "config.json"))
	require.NoError(f.t, err)
	var vc vmConfig
	require.NoError(f.t, json.Unmarshal(b, &vc))
	return vc
}

func driveIDs(vc vmConfig) []string {
	var ids []string
	for _, d := range vc.Drives {
		ids = append(ids, d.ID)
	}
	return ids
}

func TestCreateAttachesDisksInSortedOrder(t *testing.T) {
	f := newCacheFixture(t, 1, 4)
	sb := f.create("inst-a", core.CacheMount{Name: "zed", Path: "~/z"}, core.CacheMount{Name: "abs", Path: "/var/lib/x/../docker"}, core.CacheMount{Name: "mid", Path: "t/arget"})
	require.Equal(t, []core.CacheMount{{Name: "abs", Path: "/var/lib/docker"}, {Name: "mid"}, {Name: "zed"}}, sb.Caches())

	vc := f.config("inst-a")
	require.Equal(t, []string{"rootfs", "disk", "cache-abs", "cache-mid", "cache-zed"}, driveIDs(vc))
	require.Equal(t, "/disks/abs.ext4", vc.Drives[2].Path)
	require.Contains(t, vc.BootSource.BootArgs, " orc.caches=abs=/var/lib/docker,mid=-,zed=-")

	lease, err := readCacheLease(sb.dir)
	require.NoError(t, err)
	require.Len(t, lease, 3)
	call := f.calls()
	require.Equal(t, 1, strings.Count(call, "run -d"))
	prev := -1
	for _, n := range []string{"abs", "mid", "zed"} {
		v := filepath.Join(f.root, cachePoolDir, lease[n]) + ":/disks/" + n + ".ext4"
		i := strings.Index(call, "-v "+v)
		require.Greater(t, i, prev, "volume of %s in order: %s", n, call)
		prev = i
	}
}

func TestCreateWithoutCachesHasNoCacheDrives(t *testing.T) {
	f := newCacheFixture(t, 1, 4)
	f.create("inst-a")
	vc := f.config("inst-a")
	require.Equal(t, []string{"rootfs", "disk"}, driveIDs(vc))
	require.NotContains(t, vc.BootSource.BootArgs, "orc.caches")
	require.NotContains(t, f.calls(), "/disks/")
}

func TestCreateColdWithoutDisk(t *testing.T) {
	f := newCacheFixture(t, 1, 1) // room for one disk
	sb := f.create("inst-a", core.CacheMount{Name: "a", Path: "/srv/a"}, core.CacheMount{Name: "b", Path: "/srv/b"})
	require.Equal(t, []core.CacheMount{{Name: "a", Path: "/srv/a"}}, sb.Caches(), "b boots cold")
	require.True(t, strings.HasSuffix(f.config("inst-a").BootSource.BootArgs, " orc.caches=a=/srv/a"))
}

func TestCreateWithoutPoolRunsCold(t *testing.T) {
	f := newCacheFixture(t, 0, 0)
	sb := f.create("inst-a", core.CacheMount{Name: "a", Path: "/srv/a"})
	require.Empty(t, sb.Caches())
	require.NotContains(t, f.calls(), "/disks/")
}

func TestCreateRejectsBadAndTooManyCaches(t *testing.T) {
	f := newCacheFixture(t, 1, 20)
	var many []core.CacheMount
	for i := range core.MaxCaches + 1 {
		many = append(many, core.CacheMount{Name: fmt.Sprintf("c%d", i), Path: fmt.Sprintf("/srv/c%d", i)})
	}
	_, err := f.d.Create(context.Background(), core.SandboxSpec{ID: "inst-a", Caches: many})
	require.ErrorContains(t, err, "at most 8 caches")
	require.NoDirExists(t, filepath.Join(f.root, "inst-a"))
	for _, c := range []core.CacheMount{{Name: "Bad", Path: "/x"}, {Name: "a", Path: "/a b"}, {Name: "a", Path: "/a,b"}, {Name: "a", Path: "/"}} {
		_, err = f.d.Create(context.Background(), core.SandboxSpec{ID: "inst-a", Caches: []core.CacheMount{c}})
		require.Error(t, err, "%v", c)
	}
	require.Empty(t, f.pool())
}

func TestCreateFailureDiscardsDisks(t *testing.T) {
	f := newCacheFixture(t, 1, 4)
	require.NoError(t, os.WriteFile(filepath.Join(f.dir, "runfail"), nil, 0o600))
	f.serve("inst-a")
	_, err := f.d.Create(context.Background(), core.SandboxSpec{ID: "inst-a", Caches: []core.CacheMount{{Name: "a", Path: "/srv/a"}}})
	require.ErrorContains(t, err, "no kvm")
	require.Empty(t, f.pool(), "the disk of a failed create is discarded")
}

func TestCacheLeaseSurvivesSleepWakeAndAttach(t *testing.T) {
	f := newCacheFixture(t, 1, 4)
	sb := f.create("inst-a", core.CacheMount{Name: "a", Path: "/srv/a"}, core.CacheMount{Name: "b", Path: "~/b"})
	runLine := func() string {
		lines := strings.Split(strings.TrimSpace(f.calls()), "\n")
		for i := len(lines) - 1; i >= 0; i-- {
			if strings.HasPrefix(lines[i], "run -d") {
				return lines[i]
			}
		}
		return ""
	}
	first := runLine()
	ctx := context.Background()
	require.NoError(t, sb.Sleep(ctx))
	require.NoError(t, sb.Wake(ctx))
	require.Equal(t, first, runLine(), "the same volumes on every wake")

	// a worker restart: Recover keeps the sandbox and its lease, Attach reads them
	d2 := New(f.d.cfg)
	kept, err := d2.Recover(ctx)
	require.NoError(t, err)
	require.Equal(t, []string{"inst-a"}, kept)
	got, err := d2.Attach(ctx, core.SandboxSpec{ID: "inst-a"})
	require.NoError(t, err)
	require.Equal(t, sb.Caches(), got.(*sandbox).Caches())
	require.Equal(t, []string{"rootfs", "disk", "cache-a", "cache-b"}, driveIDs(f.config("inst-a")))
	require.NoError(t, got.(*sandbox).Wake(ctx))
	require.Equal(t, first, runLine())
	require.Len(t, f.pool(), 2)
}

func TestHibernateKeepsDriveVolumes(t *testing.T) {
	f := newCacheFixture(t, 1, 4)
	sb := f.create("inst-a", core.CacheMount{Name: "a", Path: "/srv/a"})
	require.NoError(t, os.MkdirAll(sb.snapshotDir(), 0o700))
	for _, n := range []string{"state", "mem"} {
		require.NoError(t, os.WriteFile(filepath.Join(sb.snapshotDir(), n), nil, 0o600))
	}
	require.NoError(t, sb.removeContainer(context.Background()))
	require.NoError(t, sb.Wake(context.Background()))
	require.Contains(t, f.calls(), ":/disks/a.ext4")
	require.NoDirExists(t, sb.snapshotDir())
}

func TestSwitchCachesAddsDisksAndLeavesSandboxAsleep(t *testing.T) {
	f := newCacheFixture(t, 1, 4)
	sb := f.create("inst-a", core.CacheMount{Name: "b", Path: "/srv/b"})
	require.NoError(t, os.MkdirAll(sb.snapshotDir(), 0o700))
	require.True(t, f.running())
	before, err := readCacheLease(sb.dir)
	require.NoError(t, err)

	ctx := context.Background()
	err = sb.SwitchCaches(ctx, []core.CacheMount{{Name: "b", Path: "/srv/b"}, {Name: "a", Path: "/home/orc/a"}, {Name: "c"}})
	require.NoError(t, err)
	require.False(t, f.running(), "the VM is stopped")
	require.NoDirExists(t, sb.snapshotDir())
	require.Equal(t, []core.CacheMount{{Name: "a", Path: "/home/orc/a"}, {Name: "b", Path: "/srv/b"}, {Name: "c"}}, sb.Caches())
	after, err := readCacheLease(sb.dir)
	require.NoError(t, err)
	require.Equal(t, before["b"], after["b"], "the disk held is kept")
	require.Equal(t, []string{"rootfs", "disk", "cache-a", "cache-b", "cache-c"}, driveIDs(f.config("inst-a")))
	require.Contains(t, f.config("inst-a").BootSource.BootArgs, " orc.caches=a=/home/orc/a,b=/srv/b,c=-")

	// nothing new: no stop
	f.serve("inst-a")
	require.NoError(t, sb.Wake(ctx))
	require.NoError(t, sb.SwitchCaches(ctx, []core.CacheMount{{Name: "a", Path: "~/elsewhere"}}))
	require.True(t, f.running())
}

func TestSwitchCachesErrors(t *testing.T) {
	f := newCacheFixture(t, 1, 20)
	sb := f.create("inst-a", core.CacheMount{Name: "abs", Path: "/srv/abs"}, core.CacheMount{Name: "home", Path: "~/h"})
	ctx := context.Background()
	err := sb.SwitchCaches(ctx, []core.CacheMount{{Name: "abs", Path: "/srv/other"}})
	require.ErrorContains(t, err, `cache "abs" is attached at /srv/abs`)
	err = sb.SwitchCaches(ctx, []core.CacheMount{{Name: "home", Path: "/srv/h"}})
	require.ErrorContains(t, err, `cache "home" is attached without an absolute path`)
	require.True(t, f.running(), "an error stops nothing")

	// the limit counts those attached earlier
	var more []core.CacheMount
	for i := range core.MaxCaches - 1 {
		more = append(more, core.CacheMount{Name: fmt.Sprintf("m%d", i), Path: fmt.Sprintf("/srv/m%d", i)})
	}
	err = sb.SwitchCaches(ctx, more)
	require.ErrorContains(t, err, "at most 8 caches")
	require.Len(t, sb.Caches(), 2)
	require.True(t, f.running())
	require.NoError(t, sb.SwitchCaches(ctx, more[:core.MaxCaches-2]))
	require.Len(t, sb.Caches(), core.MaxCaches)
}

func TestDestroyDiscardsDisks(t *testing.T) {
	f := newCacheFixture(t, 1, 4)
	sb := f.create("inst-a", core.CacheMount{Name: "a", Path: "/srv/a"})
	require.Len(t, f.pool(), 1)
	require.NoError(t, sb.Destroy(context.Background()))
	require.Empty(t, f.pool())
}

func TestRecoverDiscardsDisksOfSandboxesWithoutDisk(t *testing.T) {
	f := newCacheFixture(t, 1, 4)
	sb := f.create("inst-a", core.CacheMount{Name: "a", Path: "/srv/a"})
	require.NoError(t, os.Remove(filepath.Join(sb.dir, diskName)))
	d2 := New(f.d.cfg)
	kept, err := d2.Recover(context.Background())
	require.NoError(t, err)
	require.Empty(t, kept)
	require.Empty(t, f.pool())
}

// shares answers the shutdown script with the given filled shares.
func shares(m map[string]int) func([]string) (string, int) {
	return func(args []string) (string, int) {
		var out strings.Builder
		for _, n := range args[6:] {
			fmt.Fprintf(&out, "%s %s %d\n", cacheShareMarker, n, m[n])
		}
		return out.String(), 0
	}
}

func idleFiles(files []string) (idle, other []string) {
	for _, n := range files {
		if strings.HasSuffix(n, cacheIdleExt) {
			idle = append(idle, strings.SplitN(n, ".", 2)[0])
		} else {
			other = append(other, n)
		}
	}
	return idle, other
}

func TestReleaseCachesReturnsDisks(t *testing.T) {
	f := newCacheFixture(t, 1, 4)
	sb := f.create("inst-a", core.CacheMount{Name: "a", Path: "/srv/a"}, core.CacheMount{Name: "b", Path: "~/b"})
	f.guest = shares(map[string]int{"a": 10, "b": 80})
	var hooked []core.CacheMount
	f.d.cleanup = func(_ context.Context, _ core.Sandbox, c []core.CacheMount) error { hooked = c; return nil }
	require.NoError(t, sb.ReleaseCaches(context.Background(), true))

	idle, other := idleFiles(f.pool())
	require.Equal(t, []string{"a", "b"}, idle, "80 %% is not above the limit")
	require.Empty(t, other)
	require.False(t, f.running())
	require.Equal(t, []core.CacheMount{{Name: "a", Path: "/srv/a"}, {Name: "b"}}, hooked)
	require.NoFileExists(t, filepath.Join(sb.dir, cacheLeaseFile))
	require.Len(t, f.execs, 1)
	require.Equal(t, []string{"sudo", "-n", "sh", "-c", shutdownScript, "sh", "a", "b"}, f.execs[0])
	// the next sandbox takes the disks again
	sb2 := f.create("inst-b", core.CacheMount{Name: "a", Path: "/srv/a"})
	require.Len(t, sb2.Caches(), 1)
	idle, _ = idleFiles(f.pool())
	require.Equal(t, []string{"b"}, idle)
}

func TestReleaseCachesWakesASleepingSandbox(t *testing.T) {
	f := newCacheFixture(t, 1, 4)
	sb := f.create("inst-a", core.CacheMount{Name: "a", Path: "/srv/a"})
	require.NoError(t, sb.Sleep(context.Background()))
	f.guest = shares(map[string]int{"a": 1})
	require.NoError(t, sb.ReleaseCaches(context.Background(), true))
	require.Equal(t, 2, strings.Count(f.calls(), "run -d"), "a cold wake")
	idle, _ := idleFiles(f.pool())
	require.Equal(t, []string{"a"}, idle)
}

func TestReleaseCachesDiscardsAFullDisk(t *testing.T) {
	f := newCacheFixture(t, 1, 4)
	sb := f.create("inst-a", core.CacheMount{Name: "a", Path: "/srv/a"}, core.CacheMount{Name: "b", Path: "/srv/b"})
	f.guest = shares(map[string]int{"a": 81, "b": 12})
	require.NoError(t, sb.ReleaseCaches(context.Background(), true))
	idle, other := idleFiles(f.pool())
	require.Equal(t, []string{"b"}, idle)
	require.Empty(t, other)
}

func TestReleaseCachesDiscards(t *testing.T) {
	cases := map[string]struct {
		succeeded bool
		setup     func(f *cacheFixture, sb *sandbox)
		wantErr   string
		wantExecs int
	}{
		"not succeeded": {succeeded: false},
		"snapshot": {succeeded: true, setup: func(_ *cacheFixture, sb *sandbox) {
			require.NoError(t, os.MkdirAll(sb.snapshotDir(), 0o700))
			for _, n := range []string{"state", "mem"} {
				require.NoError(t, os.WriteFile(filepath.Join(sb.snapshotDir(), n), nil, 0o600))
			}
		}},
		"wake fails": {succeeded: true, wantErr: "wake", wantExecs: 1, setup: func(f *cacheFixture, sb *sandbox) {
			require.NoError(t, sb.Sleep(context.Background()))
			require.NoError(t, os.WriteFile(filepath.Join(f.dir, "runfail"), nil, 0o600))
		}},
		"cleanup fails": {succeeded: true, wantErr: "cleanup: unclean", setup: func(f *cacheFixture, _ *sandbox) {
			f.d.cleanup = func(context.Context, core.Sandbox, []core.CacheMount) error { return fmt.Errorf("unclean") }
		}},
		"shutdown fails": {succeeded: true, wantErr: "exit code 1", wantExecs: 1, setup: func(f *cacheFixture, _ *sandbox) {
			f.guest = func([]string) (string, int) { return "", 1 }
		}},
		"share missing": {succeeded: true, wantErr: "did not report", wantExecs: 1},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newCacheFixture(t, 1, 4)
			sb := f.create("inst-a", core.CacheMount{Name: "a", Path: "/srv/a"}, core.CacheMount{Name: "b", Path: "/srv/b"})
			if tc.setup != nil {
				tc.setup(f, sb)
			}
			err := sb.ReleaseCaches(context.Background(), tc.succeeded)
			if tc.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.wantErr)
			}
			require.Empty(t, f.pool(), "every disk is discarded")
			require.False(t, f.running())
			require.NoFileExists(t, filepath.Join(sb.dir, cacheLeaseFile))
			require.Len(t, f.execs, tc.wantExecs)
		})
	}
}

func TestReleaseCachesWithoutCaches(t *testing.T) {
	f := newCacheFixture(t, 1, 4)
	sb := f.create("inst-a")
	require.NoError(t, sb.ReleaseCaches(context.Background(), true))
	require.False(t, f.running())
}
