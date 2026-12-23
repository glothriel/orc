package firecracker

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// cachePoolDir under Config.Root holds the cache disks. It is not a
	// sandbox directory.
	cachePoolDir = "cache-pool"
	// cacheLeaseFile in a sandbox directory maps each cache name the sandbox
	// holds to the file of its disk in the pool.
	cacheLeaseFile = "caches"
	cacheIdleExt   = ".idle"
	cacheDiskExt   = ".ext4"
)

// cachePool is the worker-local pool of cache disks: sparse ext4 files, one
// lease per sandbox. A disk is <name>.<id>.ext4 while leased and
// <name>.<id>.ext4.idle while idle; the modification time of an idle disk is
// its last use (LRU).
//
// Crash order: Take writes the lease before the disk leaves idle, and names
// a new disk in the lease before its file exists; Return renames the disk to
// idle before removing the lease; Discard removes the file before the lease.
// Recover resolves every state these orders leave.
type cachePool struct {
	dir      string
	size     uint64 // bytes of one disk
	maxTotal uint64 // bytes of all disks, leased ones included
	// check declines when creating need more bytes would leave too little
	// free space on the partition (Driver.checkDisk).
	check func(need uint64) error

	mu        sync.Mutex
	recovered bool
}

func newCachePool(root string, sizeGiB, maxTotalGiB int, check func(need uint64) error) *cachePool {
	return &cachePool{
		dir:      filepath.Join(root, cachePoolDir),
		size:     uint64(max(sizeGiB, 0)) << 30,     //nolint:gosec // non-negative
		maxTotal: uint64(max(maxTotalGiB, 0)) << 30, //nolint:gosec // non-negative
		check:    check,
	}
}

// Take leases a disk of name to the sandbox in sandboxDir and returns its
// path: an idle one, else a new empty one within the budget. ok is false
// when there is none (before Recover finished, no room, no space).
func (p *cachePool) Take(sandboxDir, name string) (path string, ok bool, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.recovered || p.size == 0 {
		return "", false, nil
	}
	lease, err := readCacheLease(sandboxDir)
	if err != nil {
		return "", false, err
	}
	if file, held := lease[name]; held {
		return filepath.Join(p.dir, file), true, nil
	}
	if err := os.MkdirAll(p.dir, 0o700); err != nil {
		return "", false, fmt.Errorf("firecracker: cache pool: %w", err)
	}
	disks, err := p.list()
	if err != nil {
		return "", false, err
	}
	// the most recently used idle disk of the name
	var best *poolDisk
	for i := range disks {
		if d := &disks[i]; d.idle && d.name == name && (best == nil || d.used.After(best.used)) {
			best = d
		}
	}
	if best != nil {
		file := strings.TrimSuffix(best.file, cacheIdleExt)
		lease[name] = file
		if err := writeCacheLease(sandboxDir, lease); err != nil {
			return "", false, err
		}
		if err := os.Rename(filepath.Join(p.dir, best.file), filepath.Join(p.dir, file)); err != nil {
			_ = p.unlease(sandboxDir, name)
			return "", false, fmt.Errorf("firecracker: cache pool: %w", err)
		}
		return filepath.Join(p.dir, file), true, nil
	}
	return p.create(sandboxDir, name, lease, disks)
}

// create makes a new disk, evicting idle ones as needed.
func (p *cachePool) create(sandboxDir, name string, lease map[string]string, disks []poolDisk) (string, bool, error) {
	if p.size > p.maxTotal {
		return "", false, nil
	}
	var total uint64
	var idle []poolDisk
	for _, d := range disks {
		total += d.bytes
		if d.idle {
			idle = append(idle, d)
		}
	}
	sort.Slice(idle, func(i, j int) bool { return idle[i].used.Before(idle[j].used) })
	evict := func() bool {
		if len(idle) == 0 {
			return false
		}
		_ = os.Remove(filepath.Join(p.dir, idle[0].file))
		total -= idle[0].bytes
		idle = idle[1:]
		return true
	}
	for total+p.size > p.maxTotal {
		if !evict() {
			return "", false, nil // the rest is leased
		}
	}
	for {
		err := p.check(p.size)
		if err == nil {
			break
		}
		if !evict() {
			return "", false, nil //nolint:nilerr // no space: the sandbox runs cold
		}
	}
	file, err := newDiskFile(name)
	if err != nil {
		return "", false, err
	}
	lease[name] = file
	if err := writeCacheLease(sandboxDir, lease); err != nil {
		return "", false, err
	}
	path := filepath.Join(p.dir, file)
	if err := createSparse(path, int64(p.size)); err != nil { //nolint:gosec // a few GiB
		_ = os.Remove(path)
		err = fmt.Errorf("firecracker: cache pool: %w", err)
		_ = p.unlease(sandboxDir, name)
		return "", false, err
	}
	return path, true, nil
}

// Return makes the disk the sandbox holds for name idle, as just used.
func (p *cachePool) Return(sandboxDir, name string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	lease, err := readCacheLease(sandboxDir)
	if err != nil {
		return err
	}
	file, held := lease[name]
	if !held {
		return nil
	}
	path := filepath.Join(p.dir, file)
	if err := os.Rename(path, path+cacheIdleExt); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return p.unlease(sandboxDir, name)
		}
		return fmt.Errorf("firecracker: cache pool: %w", err)
	}
	now := time.Now()
	if err := os.Chtimes(path+cacheIdleExt, now, now); err != nil {
		return fmt.Errorf("firecracker: cache pool: %w", err)
	}
	return p.unlease(sandboxDir, name)
}

// Discard deletes the disk the sandbox holds for name.
func (p *cachePool) Discard(sandboxDir, name string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.discard(sandboxDir, name)
}

func (p *cachePool) discard(sandboxDir, name string) error {
	lease, err := readCacheLease(sandboxDir)
	if err != nil {
		return err
	}
	file, held := lease[name]
	if !held {
		return nil
	}
	if err := os.Remove(filepath.Join(p.dir, file)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("firecracker: cache pool: %w", err)
	}
	return p.unlease(sandboxDir, name)
}

// DiscardAll deletes every disk the sandbox holds.
func (p *cachePool) DiscardAll(sandboxDir string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	lease, err := readCacheLease(sandboxDir)
	if err != nil {
		return err
	}
	var errs []error
	for name := range lease {
		errs = append(errs, p.discard(sandboxDir, name))
	}
	return errors.Join(errs...)
}

// Recover resolves what a crash left, given the directories of the
// sandboxes that are kept, and opens the pool for Take. A disk with no
// lease, idle and leased, or leased by a sandbox that is gone is deleted; a
// lease without a file is dropped.
func (p *cachePool) Recover(keptDirs []string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := os.MkdirAll(p.dir, 0o700); err != nil {
		return fmt.Errorf("firecracker: cache pool: %w", err)
	}
	disks, err := p.list()
	if err != nil {
		return err
	}
	active := map[string]bool{}
	idle := map[string]bool{}
	for _, d := range disks {
		if d.idle {
			idle[strings.TrimSuffix(d.file, cacheIdleExt)] = true
		} else {
			active[d.file] = true
		}
	}
	leased := map[string]bool{}
	var errs []error
	for _, dir := range keptDirs {
		lease, err := readCacheLease(dir)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for name, file := range lease {
			switch {
			case idle[file]: // returned, but the lease was not removed yet
				_ = os.Remove(filepath.Join(p.dir, file+cacheIdleExt))
				_ = os.Remove(filepath.Join(p.dir, file))
				errs = append(errs, p.unlease(dir, name))
			case !active[file]: // named before its file existed
				errs = append(errs, p.unlease(dir, name))
			default:
				leased[file] = true
			}
		}
	}
	for _, d := range disks {
		if d.idle || leased[d.file] {
			continue
		}
		_ = os.Remove(filepath.Join(p.dir, d.file))
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("firecracker: cache pool: recover: %w", err)
	}
	p.recovered = true
	return nil
}

func (p *cachePool) unlease(sandboxDir, name string) error {
	lease, err := readCacheLease(sandboxDir)
	if err != nil {
		return err
	}
	delete(lease, name)
	return writeCacheLease(sandboxDir, lease)
}

// poolDisk is a file of the pool.
type poolDisk struct {
	file  string
	name  string
	idle  bool
	bytes uint64
	used  time.Time
}

// list reads the pool; it removes leftovers that are no disk.
func (p *cachePool) list() ([]poolDisk, error) {
	entries, err := os.ReadDir(p.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("firecracker: cache pool: %w", err)
	}
	var disks []poolDisk
	for _, e := range entries {
		file := e.Name()
		base := strings.TrimSuffix(file, cacheIdleExt)
		if !strings.HasSuffix(base, cacheDiskExt) {
			_ = os.Remove(filepath.Join(p.dir, file))
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue // removed meanwhile
		}
		stem := strings.TrimSuffix(base, cacheDiskExt)
		name, _, _ := strings.Cut(stem, ".")
		disks = append(disks, poolDisk{
			file: file, name: name, idle: base != file,
			bytes: uint64(fi.Size()), //nolint:gosec // non-negative
			used:  fi.ModTime(),
		})
	}
	return disks, nil
}

func newDiskFile(name string) (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("firecracker: cache pool: %w", err)
	}
	return name + "." + hex.EncodeToString(b[:]) + cacheDiskExt, nil
}

// readCacheLease reads the lease of the sandbox in dir: cache name → disk
// file. No file is an empty lease.
func readCacheLease(dir string) (map[string]string, error) {
	lease := map[string]string{}
	b, err := os.ReadFile(filepath.Join(dir, cacheLeaseFile)) //nolint:gosec // the sandbox's own file
	if errors.Is(err, os.ErrNotExist) {
		return lease, nil
	}
	if err != nil {
		return nil, fmt.Errorf("firecracker: cache lease: %w", err)
	}
	if err := json.Unmarshal(b, &lease); err != nil {
		return nil, fmt.Errorf("firecracker: cache lease %s: %w", dir, err)
	}
	return lease, nil
}

// writeCacheLease writes the lease atomically and durably; an empty lease
// removes the file.
func writeCacheLease(dir string, lease map[string]string) error {
	path := filepath.Join(dir, cacheLeaseFile)
	if len(lease) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("firecracker: cache lease: %w", err)
		}
		return syncDir(dir)
	}
	b, err := json.Marshal(lease)
	if err != nil {
		return fmt.Errorf("firecracker: cache lease: %w", err)
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600) //nolint:gosec // the sandbox's own file
	if err != nil {
		return fmt.Errorf("firecracker: cache lease: %w", err)
	}
	_, werr := f.Write(b)
	serr := f.Sync()
	cerr := f.Close()
	if err := errors.Join(werr, serr, cerr); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("firecracker: cache lease: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("firecracker: cache lease: %w", err)
	}
	return syncDir(dir)
}

func syncDir(dir string) error {
	d, err := os.Open(dir) //nolint:gosec // the sandbox's directory
	if err != nil {
		return fmt.Errorf("firecracker: cache lease: %w", err)
	}
	serr := d.Sync()
	cerr := d.Close()
	if err := errors.Join(serr, cerr); err != nil {
		return fmt.Errorf("firecracker: cache lease: %w", err)
	}
	return nil
}
