//go:build linux

package firecracker

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// poolFixture is a pool of 1 GiB disks, 3 GiB in total, on a partition with
// free bytes of space; sandboxes are directories under root.
type poolFixture struct {
	t    *testing.T
	root string
	p    *cachePool
	free uint64
}

func newPoolFixture(t *testing.T) *poolFixture {
	t.Helper()
	f := &poolFixture{t: t, root: t.TempDir(), free: 100 << 30}
	f.p = newCachePool(f.root, 1, 3, func(need uint64) error {
		if f.free < need {
			return errors.New("no space")
		}
		return nil
	})
	require.NoError(t, f.p.Recover(nil))
	return f
}

func (f *poolFixture) sandbox(id string) string {
	dir := filepath.Join(f.root, id)
	require.NoError(f.t, os.MkdirAll(dir, 0o700))
	return dir
}

func (f *poolFixture) files() []string {
	entries, err := os.ReadDir(f.p.dir)
	require.NoError(f.t, err)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func (f *poolFixture) take(dir, name string) string {
	f.t.Helper()
	path, ok, err := f.p.Take(dir, name)
	require.NoError(f.t, err)
	require.True(f.t, ok)
	return path
}

func TestCachePoolTakeReturnDiscard(t *testing.T) {
	f := newPoolFixture(t)
	a, b := f.sandbox("inst-a"), f.sandbox("inst-b")

	path := f.take(a, "cargo")
	fi, err := os.Stat(path)
	require.NoError(t, err)
	require.EqualValues(t, 1<<30, fi.Size())
	require.Equal(t, f.p.dir, filepath.Dir(path))
	lease, err := readCacheLease(a)
	require.NoError(t, err)
	require.Equal(t, filepath.Base(path), lease["cargo"])

	// a leased disk is not given twice
	require.NotEqual(t, path, f.take(b, "cargo"))

	// Return: idle, lease gone; the next Take gets it back
	require.NoError(t, f.p.Return(a, "cargo"))
	_, err = os.Stat(path + cacheIdleExt)
	require.NoError(t, err)
	_, err = os.Stat(filepath.Join(a, cacheLeaseFile))
	require.ErrorIs(t, err, os.ErrNotExist)
	require.Equal(t, path, f.take(a, "cargo"))

	// Discard deletes the file and the lease
	require.NoError(t, f.p.Discard(a, "cargo"))
	_, err = os.Stat(path)
	require.ErrorIs(t, err, os.ErrNotExist)
	_, err = os.Stat(filepath.Join(a, cacheLeaseFile))
	require.ErrorIs(t, err, os.ErrNotExist)
	require.NoError(t, f.p.Discard(a, "cargo"), "twice is fine")

	// another name never gets the idle disk of this one
	require.NoError(t, f.p.Return(b, "cargo"))
	other := f.take(a, "target")
	require.NotContains(t, other, "cargo")
}

func TestCachePoolConcurrentTake(t *testing.T) {
	f := newPoolFixture(t)
	f.p.maxTotal = 100 << 30
	first := f.sandbox("inst-0")
	f.take(first, "n")
	require.NoError(t, f.p.Return(first, "n"))

	var wg sync.WaitGroup
	var mu sync.Mutex
	got := map[string]int{}
	for i := range 16 {
		dir := f.sandbox("inst-" + string(rune('a'+i)))
		wg.Add(1)
		go func() {
			defer wg.Done()
			path, ok, err := f.p.Take(dir, "n")
			if err == nil && ok {
				mu.Lock()
				got[path]++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	require.Len(t, got, 16)
	for path, n := range got {
		require.Equal(t, 1, n, path)
	}
}

func TestCachePoolBudget(t *testing.T) {
	f := newPoolFixture(t)
	for _, id := range []string{"inst-a", "inst-b", "inst-c"} {
		f.take(f.sandbox(id), "n")
	}
	// 3 GiB are all leased: no disk, a cold name
	_, ok, err := f.p.Take(f.sandbox("inst-d"), "n")
	require.NoError(t, err)
	require.False(t, ok)
	_, err = os.Stat(filepath.Join(f.root, "inst-d", cacheLeaseFile))
	require.ErrorIs(t, err, os.ErrNotExist, "no lease for no disk")
	require.Len(t, f.files(), 3)
}

func TestCachePoolMinFreeDisk(t *testing.T) {
	f := newPoolFixture(t)
	f.free = 1 << 29
	_, ok, err := f.p.Take(f.sandbox("inst-a"), "n")
	require.NoError(t, err)
	require.False(t, ok)
	require.Empty(t, f.files())
}

func TestCachePoolEvictsLeastRecentlyUsedIdle(t *testing.T) {
	f := newPoolFixture(t)
	var paths []string
	for _, id := range []string{"inst-a", "inst-b", "inst-c"} {
		dir := f.sandbox(id)
		paths = append(paths, f.take(dir, "old-"+id[5:]))
	}
	// returned in the order b, a; c stays leased
	require.NoError(t, f.p.Return(filepath.Join(f.root, "inst-b"), "old-b"))
	require.NoError(t, f.p.Return(filepath.Join(f.root, "inst-a"), "old-a"))
	past := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(paths[1]+cacheIdleExt, past, past)) // b is the oldest

	f.take(f.sandbox("inst-d"), "new")
	_, err := os.Stat(paths[1] + cacheIdleExt)
	require.ErrorIs(t, err, os.ErrNotExist, "least recently used evicted")
	_, err = os.Stat(paths[0] + cacheIdleExt)
	require.NoError(t, err)
	_, err = os.Stat(paths[2])
	require.NoError(t, err, "a leased disk stays")

	// evicts a, then nothing left but leased disks
	f.take(f.sandbox("inst-e"), "new2")
	_, err = os.Stat(paths[0] + cacheIdleExt)
	require.ErrorIs(t, err, os.ErrNotExist)
	_, ok, err := f.p.Take(f.sandbox("inst-f"), "new3")
	require.NoError(t, err)
	require.False(t, ok)
	_, err = os.Stat(paths[2])
	require.NoError(t, err)
}

func TestCachePoolEvictsForFreeSpace(t *testing.T) {
	f := newPoolFixture(t)
	a := f.sandbox("inst-a")
	f.take(a, "x")
	require.NoError(t, f.p.Return(a, "x"))
	f.free = 0
	_, ok, err := f.p.Take(f.sandbox("inst-b"), "y")
	require.NoError(t, err)
	require.False(t, ok)
	require.Empty(t, f.files(), "the idle disk was evicted trying to make room")
}

func TestCachePoolTakeBeforeRecover(t *testing.T) {
	f := newPoolFixture(t)
	p := newCachePool(f.root, 1, 3, func(uint64) error { return nil })
	_, ok, err := p.Take(f.sandbox("inst-a"), "n")
	require.NoError(t, err)
	require.False(t, ok)
	require.NoError(t, p.Recover(nil))
	_, ok, err = p.Take(f.sandbox("inst-a"), "n")
	require.NoError(t, err)
	require.True(t, ok)
}

func TestCachePoolCrashStates(t *testing.T) {
	f := newPoolFixture(t)
	touch := func(name string) string {
		path := filepath.Join(f.p.dir, name)
		require.NoError(t, os.WriteFile(path, nil, 0o600))
		return path
	}
	lease := func(id string, m map[string]string) string {
		dir := f.sandbox(id)
		require.NoError(t, writeCacheLease(dir, m))
		return dir
	}

	kept := touch("kept.1.ext4")                      // leased by a kept sandbox
	noLease := touch("nolease.2.ext4")                // leased name without lease
	idleLeased := touch("both.3.ext4" + cacheIdleExt) // idle with lease
	gone := touch("gone.4.ext4")                      // sandbox gone
	idle := touch("idle.5.ext4" + cacheIdleExt)       // plain idle: stays
	tmp := touch("junk.tmp")
	dirA := lease("inst-a", map[string]string{"kept": "kept.1.ext4", "both": "both.3.ext4", "new": "new.6.ext4"})
	// inst-gone has a lease but is not kept
	lease("inst-gone", map[string]string{"gone": "gone.4.ext4"})

	p := newCachePool(f.root, 1, 3, func(uint64) error { return nil })
	require.NoError(t, p.Recover([]string{dirA}))

	exists := func(path string) bool { _, err := os.Stat(path); return err == nil }
	require.True(t, exists(kept))
	require.True(t, exists(idle))
	require.False(t, exists(noLease))
	require.False(t, exists(idleLeased))
	require.False(t, exists(gone))
	require.False(t, exists(tmp))
	got, err := readCacheLease(dirA)
	require.NoError(t, err)
	require.Equal(t, map[string]string{"kept": "kept.1.ext4"}, got, "idle-and-leased and lease-without-file are dropped")
}

// A crash between the steps of Return and Take leaves states Recover resolves
// without losing the lease's other disks.
func TestCachePoolCrashAfterReturnRename(t *testing.T) {
	f := newPoolFixture(t)
	a := f.sandbox("inst-a")
	path := f.take(a, "n")
	require.NoError(t, os.Rename(path, path+cacheIdleExt)) // Return died before removing the lease

	p := newCachePool(f.root, 1, 3, func(uint64) error { return nil })
	require.NoError(t, p.Recover([]string{a}))
	require.Empty(t, f.files())
	_, err := os.Stat(filepath.Join(a, cacheLeaseFile))
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestCachePoolDiscardAll(t *testing.T) {
	f := newPoolFixture(t)
	a := f.sandbox("inst-a")
	f.take(a, "x")
	f.take(a, "y")
	require.NoError(t, f.p.DiscardAll(a))
	require.Empty(t, f.files())
}
