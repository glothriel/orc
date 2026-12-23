package firecracker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"orc/internal/core"
)

var (
	_ core.CacheSwitcher = (*sandbox)(nil)
	_ core.CacheReleaser = (*sandbox)(nil)
)

const (
	// cachePathsFile in a sandbox's directory maps the name of each cache to
	// the absolute path the guest binds it at ("" for a cache without one).
	cachePathsFile = "cache-paths"
	// cacheDiskDir is where the runner sees the disks (one volume each).
	cacheDiskDir = "/disks"
	// releaseWakeTimeout bounds the cold wake of a release.
	releaseWakeTimeout = 5 * time.Minute
	// releaseShutdownTimeout bounds the guest's shutdown script.
	releaseShutdownTimeout = 3 * time.Minute
	// cacheShareMarker starts a line of the shutdown script's output: the
	// filled share of a cache's filesystem.
	cacheShareMarker = "orc-cache-share"
)

// CacheCleanup is run in the awake guest at release, after the job and before
// the guest shuts down; an error discards every disk of the sandbox.
type CacheCleanup func(ctx context.Context, sb core.Sandbox, caches []core.CacheMount) error

// cacheDiskFile is the volume path of a cache's disk in the runner.
func cacheDiskFile(name string) string { return cacheDiskDir + "/" + name + cacheDiskExt }

// absCachePath returns the cleaned absolute path of a cache, "" for a path
// the guest does not bind at boot (~ and relative ones: the worker mounts
// them per job).
func absCachePath(name, p string) (string, error) {
	if !strings.HasPrefix(p, "/") {
		return "", nil
	}
	clean := path.Clean(p)
	if clean == "/" {
		return "", fmt.Errorf("firecracker: cache %q: / cannot be a cache", name)
	}
	for _, r := range clean {
		if unicode.IsSpace(r) || unicode.IsControl(r) || strings.ContainsRune(",\"'\\*?[", r) {
			return "", fmt.Errorf("firecracker: cache %q: path %q has a character the boot cannot pass (space, comma, quote, backslash or glob)", name, p)
		}
	}
	return clean, nil
}

// planCaches validates the requested caches: name → absolute path ("" if none).
func planCaches(req []core.CacheMount) (map[string]string, error) {
	out := make(map[string]string, len(req))
	for _, c := range req {
		if !core.ValidCacheName(c.Name) {
			return nil, fmt.Errorf("firecracker: %q is not a cache name", c.Name)
		}
		abs, err := absCachePath(c.Name, c.Path)
		if err != nil {
			return nil, err
		}
		if old, dup := out[c.Name]; dup && old != abs {
			return nil, fmt.Errorf("firecracker: cache %q is requested with two paths", c.Name)
		}
		out[c.Name] = abs
	}
	return out, nil
}

// checkCacheLimit fails when the union of the attached and the requested
// names is above core.MaxCaches.
func checkCacheLimit(attached []core.CacheMount, want map[string]string) error {
	names := map[string]bool{}
	for _, c := range attached {
		names[c.Name] = true
	}
	for n := range want {
		names[n] = true
	}
	if len(names) > core.MaxCaches {
		return fmt.Errorf("firecracker: a sandbox has at most %d caches, %d attached and requested in all (%d attached earlier)",
			core.MaxCaches, len(names), len(attached))
	}
	return nil
}

func readCachePaths(dir string) (map[string]string, error) {
	paths := map[string]string{}
	b, err := os.ReadFile(filepath.Join(dir, cachePathsFile)) //nolint:gosec // the sandbox's own file
	if errors.Is(err, os.ErrNotExist) {
		return paths, nil
	}
	if err != nil {
		return nil, fmt.Errorf("firecracker: cache paths: %w", err)
	}
	if err := json.Unmarshal(b, &paths); err != nil {
		return nil, fmt.Errorf("firecracker: cache paths %s: %w", dir, err)
	}
	return paths, nil
}

func writeCachePaths(dir string, paths map[string]string) error {
	b, err := json.Marshal(paths)
	if err != nil {
		return fmt.Errorf("firecracker: cache paths: %w", err)
	}
	p := filepath.Join(dir, cachePathsFile)
	if err := os.WriteFile(p+".tmp", b, 0o600); err != nil {
		return fmt.Errorf("firecracker: cache paths: %w", err)
	}
	if err := os.Rename(p+".tmp", p); err != nil {
		return fmt.Errorf("firecracker: cache paths: %w", err)
	}
	return nil
}

// attachedCaches returns the caches the sandbox holds a disk for, sorted by
// name; the lease is the truth, the paths file adds the absolute paths.
func (s *sandbox) attachedCaches() ([]core.CacheMount, error) {
	lease, err := readCacheLease(s.dir)
	if err != nil {
		return nil, err
	}
	paths, err := readCachePaths(s.dir)
	if err != nil {
		return nil, err
	}
	out := make([]core.CacheMount, 0, len(lease))
	for name := range lease {
		out = append(out, core.CacheMount{Name: name, Path: paths[name]})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Caches returns the caches attached to the sandbox, sorted by name; Path is
// the absolute path the guest binds it at, "" if none.
func (s *sandbox) Caches() []core.CacheMount {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	out, err := s.attachedCaches()
	if err != nil {
		slog.Warn("sandbox caches", "sandbox", filepath.Base(s.dir), "error", err)
		return nil
	}
	return out
}

// cacheDisks returns the host path of the disk of each attached cache.
func (s *sandbox) cacheDisks() (map[string]string, error) {
	lease, err := readCacheLease(s.dir)
	if err != nil {
		return nil, err
	}
	if len(lease) == 0 {
		return nil, nil
	}
	if s.d.pool == nil {
		return nil, fmt.Errorf("firecracker: sandbox holds cache disks but sandbox.cache is not configured")
	}
	disks := make(map[string]string, len(lease))
	for name, file := range lease {
		disks[name] = filepath.Join(s.d.pool.dir, file)
	}
	return disks, nil
}

// bootCaches is the value of the boot argument orc.caches.
func bootCaches(caches []core.CacheMount) string {
	parts := make([]string, len(caches))
	for i, c := range caches {
		p := c.Path
		if p == "" {
			p = "-"
		}
		parts[i] = c.Name + "=" + p
	}
	return strings.Join(parts, ",")
}

// attachCaches takes a disk for each name of want the sandbox lacks, records
// the absolute paths and reports which names were attached now. A name
// without a disk boots cold and is logged.
func (s *sandbox) attachCaches(want map[string]string) (added []string, err error) {
	names := make([]string, 0, len(want))
	for n := range want {
		names = append(names, n)
	}
	sort.Strings(names)
	lease, err := readCacheLease(s.dir)
	if err != nil {
		return nil, err
	}
	pool := s.d.pool
	if pool == nil && len(names) > 0 {
		s.d.noPoolOnce.Do(func() {
			slog.Warn("sandbox.caches ignored: the firecracker driver has no cache pool (worker.yaml sandbox.cache); sandboxes run cold")
		})
	}
	for _, n := range names {
		if _, held := lease[n]; held {
			continue
		}
		if pool == nil {
			continue
		}
		if _, ok, err := pool.Take(s.dir, n); err != nil {
			return added, err
		} else if !ok {
			slog.Warn("sandbox cache: no disk, the sandbox runs cold for it", "sandbox", filepath.Base(s.dir), "cache", n)
			continue
		}
		added = append(added, n)
	}
	if len(added) == 0 {
		return nil, nil
	}
	paths, err := readCachePaths(s.dir)
	if err != nil {
		return added, err
	}
	for _, n := range added {
		paths[n] = want[n]
	}
	return added, writeCachePaths(s.dir, paths)
}

// SwitchCaches attaches the caches the sandbox lacks: it stops the VM without
// a snapshot, takes the disks, rewrites the config and leaves the sandbox
// asleep; the next Wake boots cold with the new drives. Nothing changes when
// no disk is added (all attached, or no disk to be had).
func (s *sandbox) SwitchCaches(ctx context.Context, req []core.CacheMount) error {
	want, err := planCaches(req)
	if err != nil {
		return err
	}
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	attached, err := s.attachedCaches()
	if err != nil {
		return err
	}
	if err := checkCacheLimit(attached, want); err != nil {
		return err
	}
	for _, a := range attached {
		if p, ok := want[a.Name]; ok && p != "" && p != a.Path {
			if a.Path == "" {
				return fmt.Errorf("firecracker: cache %q is attached without an absolute path and cannot be bound at %s", a.Name, p)
			}
			return fmt.Errorf("firecracker: cache %q is attached at %s and cannot be bound at %s", a.Name, a.Path, p)
		}
	}
	added, err := s.attachCaches(want)
	if err != nil {
		return err
	}
	if len(added) == 0 {
		return nil
	}
	fail := func(err error) error {
		for _, n := range added { // a disk without data goes back
			_ = s.d.pool.Return(s.dir, n)
		}
		return err
	}
	if s.running(ctx) {
		s.syncGuest(ctx)
	}
	if err := s.removeContainer(ctx); err != nil {
		return fail(fmt.Errorf("firecracker: switch caches: %w", err))
	}
	if err := os.RemoveAll(s.snapshotDir()); err != nil {
		return fail(fmt.Errorf("firecracker: delete snapshot: %w", err))
	}
	return s.writeConfig()
}

// ReleaseCaches ends the sandbox's leases. Without succeeded, with a
// snapshot (the guest memory is unknown) or on any failing step every disk is
// discarded; else the sandbox is woken cold if asleep, the cleanup runs, the
// guest stops dockerd, reports the filled share of each cache, unmounts and
// syncs, the VM is removed and the disks return, except the ones filled above
// core.CacheFullPercent. The sandbox is stopped after it.
func (s *sandbox) ReleaseCaches(ctx context.Context, succeeded bool) error {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	id := filepath.Base(s.dir)
	caches, err := s.attachedCaches()
	if err != nil {
		return err
	}
	// discard stops the VM and deletes every disk; cause is why, if it failed
	discard := func(cause error) error {
		errs := []error{cause}
		if err := s.removeContainer(ctx); err != nil {
			errs = append(errs, err)
		}
		if s.d.pool != nil {
			errs = append(errs, s.d.pool.DiscardAll(s.dir))
		}
		if cause != nil {
			slog.Warn("sandbox caches discarded", "sandbox", id, "error", cause)
		}
		return errors.Join(errs...)
	}
	if len(caches) == 0 {
		return s.removeContainer(ctx)
	}
	if !succeeded {
		return discard(nil)
	}
	if s.hasSnapshot() {
		slog.Info("sandbox caches discarded: the sandbox is hibernated", "sandbox", id)
		return discard(nil)
	}
	if !s.running(ctx) {
		wctx, cancel := context.WithTimeout(ctx, releaseWakeTimeout)
		err := s.Wake(wctx)
		cancel()
		if err != nil {
			return discard(fmt.Errorf("firecracker: release caches: wake: %w", err))
		}
	}
	if hook := s.d.cleanup; hook != nil {
		if err := hook(ctx, s, caches); err != nil {
			return discard(fmt.Errorf("firecracker: release caches: cleanup: %w", err))
		}
	}
	shares, err := s.shutdownGuest(ctx, caches)
	if err != nil {
		return discard(fmt.Errorf("firecracker: release caches: guest shutdown: %w", err))
	}
	if err := s.removeContainer(ctx); err != nil {
		return discard(fmt.Errorf("firecracker: release caches: %w", err))
	}
	var errs []error
	for _, c := range caches {
		if share := shares[c.Name]; share > core.CacheFullPercent {
			slog.Warn("sandbox cache disk is full, discarded", "sandbox", id, "cache", c.Name, "filled_percent", share)
			errs = append(errs, s.d.pool.Discard(s.dir, c.Name))
			continue
		}
		if err := s.d.pool.Return(s.dir, c.Name); err != nil {
			errs = append(errs, err, s.d.pool.Discard(s.dir, c.Name))
		}
	}
	return errors.Join(errs...)
}

// shutdownScript stops dockerd, prints the filled share of each cache
// (arguments) and unmounts every mount of its device, then syncs.
const shutdownScript = `set -eu
if pgrep -x dockerd >/dev/null; then
  pkill -TERM -x dockerd
  i=0
  while pgrep -x dockerd >/dev/null; do
    i=$((i + 1)); [ "$i" -le 600 ] || { echo "dockerd did not stop" >&2; exit 1; }
    sleep 0.1
  done
fi
for name in "$@"; do
  dir=/cache/$name
  echo "` + cacheShareMarker + ` $name $(df --output=pcent "$dir" | tail -n 1 | tr -dc 0-9)"
  dev=$(awk -v d="$dir" '$5 == d { print $3 }' /proc/self/mountinfo | tail -n 1)
  [ -n "$dev" ] || { echo "$dir is not mounted" >&2; exit 1; }
  for target in $(awk -v dev="$dev" '$3 == dev { print $5 }' /proc/self/mountinfo | sort -r); do
    umount "$target"
  done
done
sync
`

// shutdownGuest runs shutdownScript and returns the filled share of each
// cache in percent.
func (s *sandbox) shutdownGuest(ctx context.Context, caches []core.CacheMount) (map[string]int, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseShutdownTimeout)
	defer cancel()
	args := []string{"sudo", "-n", "sh", "-c", shutdownScript, "sh"}
	for _, c := range caches {
		args = append(args, c.Name)
	}
	var out, errOut bytes.Buffer
	code, err := s.Exec(ctx, core.SandboxExec{Args: args, Stdout: &out, Stderr: &errOut})
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, fmt.Errorf("exit code %d: %s", code, strings.TrimSpace(errOut.String()))
	}
	shares := map[string]int{}
	for _, line := range strings.Split(out.String(), "\n") {
		f := strings.Fields(line)
		if len(f) != 3 || f[0] != cacheShareMarker {
			continue
		}
		n, err := strconv.Atoi(f[2])
		if err != nil {
			return nil, fmt.Errorf("filled share of cache %s: %q", f[1], f[2])
		}
		shares[f[1]] = n
	}
	for _, c := range caches {
		if _, ok := shares[c.Name]; !ok {
			return nil, fmt.Errorf("the guest did not report the filled share of cache %s", c.Name)
		}
	}
	return shares, nil
}
