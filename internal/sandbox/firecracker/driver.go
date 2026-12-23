package firecracker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/dustin/go-humanize"

	"orc/internal/core"
)

// Config is the driver's setup.
type Config struct {
	// RootfsDir holds rootfs.ext4, the sandbox's filesystem (a sandbox-rootfs artifact).
	RootfsDir string
	// Images maps an image name to the directory of its rootfs.ext4, default
	// included.
	Images map[string]string
	// BootDir holds vmlinux and initrd.cpio (a sandbox-boot artifact).
	BootDir string
	// Runner is the runner container image (one container per VM).
	Runner string
	// Root holds a directory per sandbox: its disk and config.
	Root string
	// Sockets holds a directory per sandbox for its vsock sockets, short
	// enough for unix socket paths (default $XDG_RUNTIME_DIR/orc-sandboxes,
	// else <temp dir>/orc-sandboxes-<uid>).
	Sockets   string
	VCPUs     int
	MemoryMiB int
	// DiskSizeGiB is the size of each sandbox's sparse writable disk
	// (default 20).
	DiskSizeGiB int
	// BootTimeout bounds the wait for the sandbox to serve commands.
	BootTimeout time.Duration
	// Docker is the docker command (default "docker").
	Docker string
	// SleepMode is how a sandbox sleeps: SleepStop (default) stops the VM and
	// keeps the disk, SleepHibernate also keeps the memory and the processes.
	SleepMode string
	// MinFreeDisk is the free space (bytes) on Root's partition that Create,
	// Wake and a hibernate snapshot must leave; they are declined with
	// core.ErrNoDiskSpace otherwise. 0: DefaultMinFreeDisk of the partition.
	MinFreeDisk uint64
	// BlockedCIDRs are the CIDRs (sandbox.blocked_cidrs) the runner drops on
	// the NAT before any ACCEPT of the VM's tap; the runner skips IPv6 ones.
	BlockedCIDRs []string
	// FreeDisk returns the free and total bytes of the partition holding
	// path (default statfs).
	FreeDisk func(path string) (free, total uint64, err error)
	// CacheSizeGiB is the size of each cache disk and CacheMaxTotalGiB the
	// size of all of them, leased ones included (sandbox.cache). 0: no pool.
	CacheSizeGiB     int
	CacheMaxTotalGiB int
}

// DefaultMinFreeDisk is min(total/10, 5 GiB).
func DefaultMinFreeDisk(total uint64) uint64 {
	return min(total/10, 5<<30)
}

func statfsFree(path string) (free, total uint64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, err //nolint:wrapcheck // wrapped by the caller
	}
	bs := uint64(st.Bsize) //nolint:gosec // a block size
	return st.Bavail * bs, st.Blocks * bs, nil
}

// checkDisk declines (core.ErrNoDiskSpace) when using need more bytes
// would leave less than the minimum free on the sandboxes' partition.
func (d *Driver) checkDisk(need uint64) error {
	dir := d.cfg.Root
	for {
		if _, err := os.Stat(dir); err == nil || filepath.Dir(dir) == dir {
			break
		}
		dir = filepath.Dir(dir) // Root is made by the first sandbox
	}
	free, total, err := d.cfg.FreeDisk(dir)
	if err != nil {
		return fmt.Errorf("firecracker: free disk: %w", err)
	}
	minFree := d.cfg.MinFreeDisk
	if minFree == 0 {
		minFree = DefaultMinFreeDisk(total)
	}
	if free < need || free-need < minFree {
		return fmt.Errorf("firecracker: %w: %s free, %s needed to stay above the minimum %s (sandbox.min_free_disk)",
			core.ErrNoDiskSpace, humanize.IBytes(free), humanize.IBytes(need), humanize.IBytes(minFree))
	}
	return nil
}

// The values of Config.SleepMode.
const (
	SleepStop      = "stop"
	SleepHibernate = "hibernate"
)

// Driver creates Firecracker sandboxes.
type Driver struct {
	cfg  Config
	pool *cachePool // nil without sandbox.cache
	// cleanup runs in the guest of a sandbox at ReleaseCaches; nil accepts.
	cleanup CacheCleanup
	// noPoolOnce logs once that sandbox.caches runs cold without a pool.
	noPoolOnce sync.Once
}

var (
	_ core.SandboxDriver = (*Driver)(nil)
	_ core.Sleeper       = (*sandbox)(nil)
	_ core.ImageSwitcher = (*sandbox)(nil)
	_ core.DaemonTokener = (*sandbox)(nil)
)

// imageFile in a sandbox's directory records the name of its image.
const imageFile = "image"

// daemonTokenFile in a sandbox's directory holds its daemon token.
const daemonTokenFile = "daemon-token"

// readDaemonToken returns the token recorded in dir, "" when there is none.
func readDaemonToken(dir string) (string, error) {
	b, err := os.ReadFile(filepath.Join(dir, daemonTokenFile))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("firecracker: %w", err)
	}
	return strings.TrimSpace(string(b)), nil
}

// DaemonToken returns the daemon token the sandbox was created with ("" if
// none), so that Attach after a worker restart keeps it.
func (s *sandbox) DaemonToken() string { return s.daemonToken }

// setDaemonToken records the daemon token in the sandbox's directory.
func (s *sandbox) setDaemonToken(token string) error {
	if token == "" {
		return nil
	}
	if err := os.WriteFile(filepath.Join(s.dir, daemonTokenFile), []byte(token+"\n"), 0o600); err != nil {
		return fmt.Errorf("firecracker: %w", err)
	}
	s.daemonToken = token
	return nil
}

// DefaultImage is the image of a spec without one.
const DefaultImage = "default"

// imageDir returns the directory of the named image ("" is the default).
func (d *Driver) imageDir(name string) (string, error) {
	if name == "" {
		name = DefaultImage
	}
	if dir, ok := d.cfg.Images[name]; ok {
		return dir, nil
	}
	if name == DefaultImage {
		return d.cfg.RootfsDir, nil
	}
	return "", fmt.Errorf("firecracker: unknown image %q", name)
}

// readImage returns the image recorded in dir; a missing file is the default.
func readImage(dir string) (string, error) {
	b, err := os.ReadFile(filepath.Join(dir, imageFile))
	if errors.Is(err, os.ErrNotExist) {
		return DefaultImage, nil
	}
	if err != nil {
		return "", fmt.Errorf("firecracker: %w", err)
	}
	if name := strings.TrimSpace(string(b)); name != "" {
		return name, nil
	}
	return DefaultImage, nil
}

// Image returns the sandbox's current image.
func (s *sandbox) Image() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.image
}

// setImage records the image in the sandbox's directory and in memory.
func (s *sandbox) setImage(name string) error {
	if err := os.WriteFile(filepath.Join(s.dir, imageFile), []byte(name+"\n"), 0o600); err != nil {
		return fmt.Errorf("firecracker: %w", err)
	}
	s.mu.Lock()
	s.image = name
	s.mu.Unlock()
	return nil
}

// SwitchImage stops the VM without a snapshot, deletes a snapshot and
// records the image; the sandbox is asleep after it and the next Wake boots
// cold on the new image. The writable disk is kept; the boot init clears the
// overlay layer when it sees the new image.
func (s *sandbox) SwitchImage(ctx context.Context, name string) error {
	if _, err := s.d.imageDir(name); err != nil {
		return err
	}
	if s.running(ctx) {
		s.syncGuest(ctx)
	}
	if err := s.removeContainer(ctx); err != nil {
		return fmt.Errorf("firecracker: switch image: %w", err)
	}
	if err := os.RemoveAll(s.snapshotDir()); err != nil {
		return fmt.Errorf("firecracker: delete snapshot: %w", err)
	}
	if err := s.setImage(name); err != nil {
		return err
	}
	return s.writeConfig()
}

// New returns a driver, with defaults for unset fields.
func New(cfg Config) *Driver {
	if cfg.VCPUs == 0 {
		cfg.VCPUs = 2
	}
	if cfg.MemoryMiB == 0 {
		cfg.MemoryMiB = 2048
	}
	if cfg.DiskSizeGiB == 0 {
		cfg.DiskSizeGiB = 20
	}
	if cfg.BootTimeout == 0 {
		cfg.BootTimeout = 60 * time.Second
	}
	if cfg.FreeDisk == nil {
		cfg.FreeDisk = statfsFree
	}
	if cfg.Docker == "" {
		cfg.Docker = "docker"
	}
	if cfg.Sockets == "" {
		if rt := os.Getenv("XDG_RUNTIME_DIR"); rt != "" {
			cfg.Sockets = filepath.Join(rt, "orc-sandboxes")
		} else {
			cfg.Sockets = filepath.Join(os.TempDir(), fmt.Sprintf("orc-sandboxes-%d", os.Getuid()))
		}
	}
	d := &Driver{cfg: cfg, cleanup: dockerCleanup}
	if cfg.CacheSizeGiB > 0 && cfg.CacheMaxTotalGiB > 0 {
		d.pool = newCachePool(cfg.Root, cfg.CacheSizeGiB, cfg.CacheMaxTotalGiB, d.checkDisk)
	}
	return d
}

var validID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,40}$`)

// vmConfig is Firecracker's --config-file.
type vmConfig struct {
	BootSource struct {
		Kernel   string `json:"kernel_image_path"`
		Initrd   string `json:"initrd_path"`
		BootArgs string `json:"boot_args"`
	} `json:"boot-source"`
	Drives  []vmDrive `json:"drives"`
	Machine struct {
		VCPUs  int `json:"vcpu_count"`
		MemMiB int `json:"mem_size_mib"`
	} `json:"machine-config"`
	Network []struct {
		ID  string `json:"iface_id"`
		Dev string `json:"host_dev_name"`
		MAC string `json:"guest_mac"`
	} `json:"network-interfaces"`
	Vsock struct {
		CID  int    `json:"guest_cid"`
		Path string `json:"uds_path"`
	} `json:"vsock"`
	Entropy struct{} `json:"entropy"`
}

type vmDrive struct {
	ID       string `json:"drive_id"`
	Path     string `json:"path_on_host"`
	Root     bool   `json:"is_root_device"`
	ReadOnly bool   `json:"is_read_only"`
}

// diskName is the sandbox's writable disk in its directory.
const diskName = "disk.ext4"

// Paths inside the runner container (see images/firecracker/runner).
const (
	vmDir       = "/vm"
	sockDir     = "/sock"
	rootfsMount = "/rootfs"
	bootMount   = "/boot"
	vsockName   = "v.sock"
	sandboxCID  = 3
	// maxSocketPath is the longest unix socket path (sun_path, with NUL).
	maxSocketPath = 107
)

// Create prepares the sandbox (disk, listeners, config) and boots a VM,
// waiting until the sandbox serves commands.
func (d *Driver) Create(ctx context.Context, spec core.SandboxSpec) (core.Sandbox, error) {
	if err := d.checkDisk(0); err != nil {
		return nil, err
	}
	if _, err := d.imageDir(spec.Image); err != nil {
		return nil, err
	}
	want, err := planCaches(spec.Caches)
	if err != nil {
		return nil, err
	}
	if err := checkCacheLimit(nil, want); err != nil {
		return nil, err
	}
	s, err := d.open(spec)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			_ = s.Destroy(context.WithoutCancel(ctx))
		}
	}()
	// The writable disk is sparse and unformatted: the runner formats it.
	if err := createSparse(filepath.Join(s.dir, diskName), int64(d.cfg.DiskSizeGiB)<<30); err != nil {
		return nil, fmt.Errorf("firecracker: disk: %w", err)
	}
	image := spec.Image
	if image == "" {
		image = DefaultImage
	}
	if err := s.setImage(image); err != nil {
		return nil, err
	}
	if err := s.setDaemonToken(spec.DaemonToken); err != nil {
		return nil, err
	}
	if _, err := s.attachCaches(want); err != nil {
		return nil, err
	}
	if err := s.writeConfig(); err != nil {
		return nil, err
	}
	if err := s.Wake(ctx); err != nil {
		return nil, err
	}
	ok = true
	return s, nil
}

// Attach returns the sleeping sandbox of spec.ID that Recover kept, or
// core.ErrSandboxGone when it has no disk.
func (d *Driver) Attach(_ context.Context, spec core.SandboxSpec) (core.Sandbox, error) {
	if !validID.MatchString(spec.ID) {
		return nil, fmt.Errorf("firecracker: bad sandbox id %q", spec.ID)
	}
	if _, err := os.Stat(filepath.Join(d.cfg.Root, spec.ID, diskName)); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("firecracker: sandbox %s: %w", spec.ID, core.ErrSandboxGone)
		}
		return nil, fmt.Errorf("firecracker: %w", err)
	}
	image, err := readImage(filepath.Join(d.cfg.Root, spec.ID))
	if err != nil {
		return nil, err
	}
	if _, err := d.imageDir(image); err != nil {
		return nil, err
	}
	s, err := d.open(spec)
	if err != nil {
		return nil, err
	}
	s.image = image
	if s.daemonToken, err = readDaemonToken(s.dir); err != nil {
		_ = s.closeListeners()
		return nil, err
	}
	if s.daemonToken == "" {
		// a sandbox made before the daemon token: a cold boot gets it
		if err := s.setDaemonToken(spec.DaemonToken); err != nil {
			_ = s.closeListeners()
			return nil, err
		}
	}
	// the listeners of the earlier process are stale; the config is rewritten
	// so that it matches the spec
	if err := s.writeConfig(); err != nil {
		_ = s.closeListeners()
		return nil, err
	}
	return s, nil
}

// open makes the directories and the listeners of the spec's gateways: the
// parts of a sandbox that last across its sleeps.
func (d *Driver) open(spec core.SandboxSpec) (*sandbox, error) {
	if !validID.MatchString(spec.ID) {
		return nil, fmt.Errorf("firecracker: bad sandbox id %q", spec.ID)
	}
	dir, err := filepath.Abs(filepath.Join(d.cfg.Root, spec.ID))
	if err != nil {
		return nil, fmt.Errorf("firecracker: %w", err)
	}
	socks, err := filepath.Abs(filepath.Join(d.cfg.Sockets, spec.ID))
	if err != nil {
		return nil, fmt.Errorf("firecracker: %w", err)
	}
	if n := len(filepath.Join(socks, vsockName+"_65535")); n > maxSocketPath {
		return nil, fmt.Errorf("firecracker: socket directory %s is too long for unix sockets (%d > %d bytes)", socks, n, maxSocketPath)
	}
	for _, p := range []string{dir, socks} {
		if err := os.MkdirAll(p, 0o700); err != nil {
			return nil, fmt.Errorf("firecracker: %w", err)
		}
	}
	s := &sandbox{d: d, dir: dir, socks: socks, container: "orc-sandbox-" + spec.ID, ports: map[string]uint32{}, listeners: map[string]net.Listener{}, gateways: spec.Gateways, image: DefaultImage}
	// The host side of each gateway: Firecracker connects a sandbox's
	// connection to vsock port P to the socket <uds_path>_P.
	assigned := assignPorts(spec)
	for _, gw := range spec.Gateways {
		p := assigned[gw]
		path := filepath.Join(socks, fmt.Sprintf("%s_%d", vsockName, p))
		_ = os.Remove(path) // a stale socket of an earlier process
		lis, err := net.Listen("unix", path)
		if err != nil {
			_ = s.closeListeners()
			return nil, fmt.Errorf("firecracker: gateway %s: %w", gw, err)
		}
		s.ports[gw], s.listeners[gw] = p, lis
	}
	return s, nil
}

// assignPorts gives each gateway of the spec its sandbox port: the fixed one
// of spec.Ports, else the next free port from firstGatewayPort upward, skipping
// the fixed ones, so that a fixed port never moves another gateway.
func assignPorts(spec core.SandboxSpec) map[string]uint32 {
	out := make(map[string]uint32, len(spec.Gateways))
	used := map[uint32]bool{}
	for _, gw := range spec.Gateways {
		if p, ok := spec.Ports[gw]; ok {
			out[gw] = uint32(p)    //nolint:gosec // validated 1024-65535
			used[uint32(p)] = true //nolint:gosec // validated 1024-65535
		}
	}
	next := uint32(firstGatewayPort)
	for _, gw := range spec.Gateways {
		if _, ok := out[gw]; ok {
			continue
		}
		for used[next] {
			next++
		}
		out[gw] = next
		used[next] = true
	}
	return out
}

// writeConfig writes Firecracker's config of the sandbox's VMs.
func (s *sandbox) writeConfig() error {
	d := s.d
	ports := make([]string, 0, len(s.gateways))
	for _, gw := range s.gateways {
		ports = append(ports, strconv.Itoa(int(s.ports[gw])))
	}
	caches, err := s.attachedCaches()
	if err != nil {
		return err
	}
	var vc vmConfig
	vc.BootSource.Kernel = bootMount + "/vmlinux"
	vc.BootSource.Initrd = bootMount + "/initrd.cpio"
	vc.BootSource.BootArgs = fmt.Sprintf("console=ttyS0 reboot=k panic=1 pci=off quiet %s=%s %s=%d %s=%s",
		paramForward, strings.Join(ports, ","), paramNow, time.Now().Unix(), paramImage, s.Image())
	if s.daemonToken != "" {
		vc.BootSource.BootArgs += " " + paramDaemonToken + "=" + s.daemonToken
	}
	if len(caches) > 0 {
		vc.BootSource.BootArgs += " " + paramCaches + "=" + bootCaches(caches)
	}
	// The rootfs is vda (read-only, shared, not the root device: the initrd
	// mounts it), the writable disk is vdb, the cache disks follow in the
	// sorted order of their names.
	vc.Drives = append(vc.Drives,
		vmDrive{ID: "rootfs", Path: rootfsMount + "/rootfs.ext4", ReadOnly: true},
		vmDrive{ID: "disk", Path: vmDir + "/" + diskName})
	for _, c := range caches {
		vc.Drives = append(vc.Drives, vmDrive{ID: "cache-" + c.Name, Path: cacheDiskFile(c.Name)})
	}
	vc.Machine.VCPUs, vc.Machine.MemMiB = d.cfg.VCPUs, d.cfg.MemoryMiB
	vc.Network = append(vc.Network, struct {
		ID  string `json:"iface_id"`
		Dev string `json:"host_dev_name"`
		MAC string `json:"guest_mac"`
	}{ID: "eth0", Dev: "tap0", MAC: "06:00:ac:10:00:02"})
	vc.Vsock.CID, vc.Vsock.Path = sandboxCID, sockDir+"/"+vsockName
	b, err := json.MarshalIndent(vc, "", "  ")
	if err != nil {
		return fmt.Errorf("firecracker: %w", err)
	}
	if err := os.WriteFile(filepath.Join(s.dir, "config.json"), b, 0o600); err != nil {
		return fmt.Errorf("firecracker: %w", err)
	}
	return nil
}

// Wake starts a VM on the sandbox's disk and waits until it serves
// commands. The runner formats the disk only when it holds no filesystem.
func (s *sandbox) Wake(ctx context.Context) error {
	if err := s.d.checkDisk(0); err != nil {
		return err
	}
	imageDir, err := s.d.imageDir(s.Image())
	if err != nil {
		return err
	}
	rootfs, err := filepath.Abs(imageDir)
	if err != nil {
		return fmt.Errorf("firecracker: %w", err)
	}
	boot, err := filepath.Abs(s.d.cfg.BootDir)
	if err != nil {
		return fmt.Errorf("firecracker: %w", err)
	}
	_ = s.removeContainer(ctx) // a stopped container of the same name
	// the VM's vsock socket of an earlier VM would pass for the new one's
	_ = os.Remove(filepath.Join(s.socks, vsockName))
	// the runner restores the VM from the snapshot when one is there
	hibernated := s.hasSnapshot()
	if !hibernated {
		// a cold boot sets the guest clock from orc.now of the config: written
		// at create, it would put a woken VM back to that time
		if err := s.writeConfig(); err != nil {
			return err
		}
	}
	// the runner NATs the VM's tap to the container's eth0: that forwards
	// only with ip_forward in the container's own namespace, which otherwise
	// inherits the host's value (0 on a host that does not route)
	args := []string{"run", "-d", "--name", s.container,
		"--device", "/dev/kvm", "--device", "/dev/net/tun", "--cap-add", "NET_ADMIN", "--sysctl", "net.ipv4.ip_forward=1",
		"-e", "ORC_BLOCKED_CIDRS=" + strings.Join(s.d.cfg.BlockedCIDRs, ","),
		"-v", s.dir + ":" + vmDir, "-v", s.socks + ":" + sockDir, "-v", rootfs + ":" + rootfsMount + ":ro", "-v", boot + ":" + bootMount + ":ro"}
	// a cache disk is its own volume, at the same path on every wake (a
	// snapshot names it); a missing file would become a directory
	disks, err := s.cacheDisks()
	if err != nil {
		return err
	}
	names := make([]string, 0, len(disks))
	for n := range disks {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if _, err := os.Stat(disks[n]); err != nil {
			return fmt.Errorf("firecracker: cache %s: %w", n, err)
		}
		args = append(args, "-v", disks[n]+":"+cacheDiskFile(n))
	}
	run := exec.CommandContext(ctx, s.d.cfg.Docker, append(args, s.d.cfg.Runner)...) //nolint:gosec // configured docker command
	if out, err := run.CombinedOutput(); err != nil {
		return fmt.Errorf("firecracker: docker run: %w: %s", err, out)
	}
	if err := s.waitReady(ctx); err != nil {
		return err
	}
	if !hibernated {
		return nil
	}
	// the snapshot is spent: a later sleep or restart must not load it
	if err := os.RemoveAll(s.snapshotDir()); err != nil {
		return fmt.Errorf("firecracker: delete snapshot: %w", err)
	}
	// the restored guest clock stands where the VM was paused
	var clockOut bytes.Buffer
	code, err := s.Exec(ctx, core.SandboxExec{Args: []string{"sudo", "-n", "date", "-u", "-s", "@" + strconv.FormatInt(time.Now().Unix(), 10)}, Stdout: &clockOut, Stderr: &clockOut})
	if err != nil {
		return fmt.Errorf("firecracker: set clock: %w", err)
	}
	if code != 0 {
		return fmt.Errorf("firecracker: set clock: exit code %d: %s", code, strings.TrimSpace(clockOut.String()))
	}
	return nil
}

// snapshotDir holds the memory snapshot of a hibernated sandbox (the
// runner's /vm/snapshot).
func (s *sandbox) snapshotDir() string { return filepath.Join(s.dir, "snapshot") }

// hasSnapshot reports whether a complete snapshot is there (the runner
// writes state last).
func (s *sandbox) hasSnapshot() bool {
	for _, n := range []string{"state", "mem"} {
		if _, err := os.Stat(filepath.Join(s.snapshotDir(), n)); err != nil {
			return false
		}
	}
	return true
}

// Sleep removes the VM's container and keeps the directory, the disk, the
// sockets and the listeners. In hibernate mode a snapshot of the running
// VM is taken first and kept too; without a running VM it is a stop.
func (s *sandbox) Sleep(ctx context.Context) error {
	if s.running(ctx) {
		s.syncGuest(ctx) // the stop must not lose what the page cache holds
		if s.d.cfg.SleepMode == SleepHibernate {
			// the snapshot takes the VM's memory in disk space
			// when that would leave too little, the sleep is a stop, which
			// writes nothing
			if err := s.d.checkDisk(uint64(s.d.cfg.MemoryMiB) << 20); err != nil { //nolint:gosec // positive
				slog.Warn("sandbox hibernate: too little disk space, stopping instead (processes are lost)", "sandbox", filepath.Base(s.dir), "error", err)
			} else if err := s.snapshot(ctx); err != nil {
				return fmt.Errorf("firecracker: hibernate: %w", err)
			}
		}
	}
	if err := s.removeContainer(ctx); err != nil {
		return fmt.Errorf("firecracker: sleep: %w", err)
	}
	return nil
}

// snapshot runs the runner's snapshot script, which pauses the VM and
// writes its memory and state to the snapshot directory; the VM runs on
// when it fails.
func (s *sandbox) snapshot(ctx context.Context) error {
	// the directory is the worker's, so it can delete the root's files in it
	_ = os.RemoveAll(s.snapshotDir())
	if err := os.Mkdir(s.snapshotDir(), 0o700); err != nil {
		return err //nolint:wrapcheck // wrapped by the caller
	}
	out, err := exec.CommandContext(ctx, s.d.cfg.Docker, "exec", s.container, "/usr/local/bin/snapshot.sh").CombinedOutput() //nolint:gosec // configured docker command
	if err != nil {
		_ = os.RemoveAll(s.snapshotDir())
		return fmt.Errorf("snapshot: %w: %s", err, out)
	}
	return nil
}

// syncGuest runs sync in the guest, so a stop of the VM loses no writes that
// are still in its page cache. A failure is logged: the stop goes on.
func (s *sandbox) syncGuest(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), syncTimeout)
	defer cancel()
	code, err := s.Exec(ctx, core.SandboxExec{Args: []string{"sync"}})
	if err == nil && code != 0 {
		err = fmt.Errorf("exit code %d", code)
	}
	if err != nil {
		slog.Warn("sandbox sync before stop", "sandbox", filepath.Base(s.dir), "error", err)
	}
}

// syncTimeout bounds the guest sync before a stop.
const syncTimeout = 60 * time.Second

func (s *sandbox) removeContainer(ctx context.Context) error {
	out, err := exec.CommandContext(context.WithoutCancel(ctx), s.d.cfg.Docker, "rm", "-f", s.container).CombinedOutput() //nolint:gosec // configured docker command
	if err != nil && !bytes.Contains(out, []byte("No such container")) {
		return fmt.Errorf("docker rm: %w: %s", err, out)
	}
	return nil
}

func (s *sandbox) closeListeners() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var errs []error
	for _, l := range s.listeners {
		if err := l.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			errs = append(errs, err)
		}
	}
	s.listeners = map[string]net.Listener{}
	return errors.Join(errs...)
}

// createSparse makes a file of size bytes without allocating blocks.
func createSparse(path string, size int64) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // path in the sandbox directory
	if err != nil {
		return err //nolint:wrapcheck // wrapped by the caller
	}
	if err := f.Truncate(size); err != nil {
		_ = f.Close()
		return err //nolint:wrapcheck // wrapped by the caller
	}
	return f.Close() //nolint:wrapcheck // wrapped by the caller
}

type sandbox struct {
	d         *Driver
	dir       string
	socks     string
	container string
	ports     map[string]uint32
	gateways  []string
	image     string // guarded by mu
	// daemonToken is set by Create and Attach, before the sandbox is shared.
	daemonToken string
	mu          sync.Mutex
	listeners   map[string]net.Listener
	// cacheMu serializes SwitchCaches, ReleaseCaches and Caches.
	cacheMu sync.Mutex
}

// Listen returns the gateway's socket; inside it is 127.0.0.1:<port>.
func (s *sandbox) Listen(gateway string) (net.Listener, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	lis, ok := s.listeners[gateway]
	if !ok {
		return nil, "", fmt.Errorf("firecracker: gateway %s is not in the spec", gateway)
	}
	return lis, fmt.Sprintf("127.0.0.1:%d", s.ports[gateway]), nil
}

// dialSandbox opens a stream to the sandbox's port through Firecracker's
// vsock socket ("CONNECT <port>" handshake).
func (s *sandbox) dialSandbox(ctx context.Context, port int) (net.Conn, *bufio.Reader, error) {
	var dl net.Dialer
	c, err := dl.DialContext(ctx, "unix", filepath.Join(s.socks, vsockName))
	if err != nil {
		return nil, nil, fmt.Errorf("vsock: %w", err)
	}
	if _, err := fmt.Fprintf(c, "CONNECT %d\n", port); err != nil {
		_ = c.Close()
		return nil, nil, fmt.Errorf("vsock: %w", err)
	}
	br := bufio.NewReader(c)
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	line, err := br.ReadString('\n')
	_ = c.SetReadDeadline(time.Time{})
	if err != nil || !strings.HasPrefix(line, "OK ") {
		_ = c.Close()
		return nil, nil, fmt.Errorf("vsock: connect %d: %q: %w", port, line, err)
	}
	return c, br, nil
}

// waitReady pings the sandbox until it answers, the container exits or
// the boot timeout passes.
func (s *sandbox) waitReady(ctx context.Context) error {
	deadline := time.Now().Add(s.d.cfg.BootTimeout)
	for {
		code, err := s.Exec(ctx, core.SandboxExec{})
		if err == nil && code == 0 {
			return nil
		}
		if !s.running(ctx) {
			return fmt.Errorf("firecracker: the VM stopped while booting:\n%s", s.logs(ctx))
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("firecracker: the sandbox did not start in %s (%w):\n%s", s.d.cfg.BootTimeout, err, s.logs(ctx))
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("firecracker: %w", ctx.Err())
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (s *sandbox) running(ctx context.Context) bool {
	out, err := exec.CommandContext(ctx, s.d.cfg.Docker, "inspect", "-f", "{{.State.Running}}", s.container).Output() //nolint:gosec // configured docker command
	return err == nil && strings.TrimSpace(string(out)) == "true"
}

// logs is the tail of the runner's output (the VM's console).
func (s *sandbox) logs(ctx context.Context) string {
	out, _ := exec.CommandContext(context.WithoutCancel(ctx), s.d.cfg.Docker, "logs", "--tail", "40", s.container).CombinedOutput() //nolint:gosec // configured docker command
	return string(out)
}

// Exec runs a command in the sandbox; no Args is a ping.
func (s *sandbox) Exec(ctx context.Context, spec core.SandboxExec) (int, error) {
	c, br, err := s.dialSandbox(ctx, execPort)
	if err != nil {
		return 0, err
	}
	defer func() { _ = c.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stop()
	req, err := json.Marshal(execRequest{Args: spec.Args, Env: spec.Env, Dir: spec.Dir})
	if err != nil {
		return 0, fmt.Errorf("exec: %w", err)
	}
	if _, err := c.Write(append(req, '\n')); err != nil {
		return 0, fmt.Errorf("exec: %w", err)
	}
	if len(spec.Args) > 0 {
		go sendStdin(c, spec.Stdin)
	}
	stdout, stderr := orDiscard(spec.Stdout), orDiscard(spec.Stderr)
	for {
		typ, p, err := readFrame(br)
		if err != nil {
			if ctx.Err() != nil {
				return 0, fmt.Errorf("exec: %w", ctx.Err())
			}
			if errors.Is(err, io.EOF) {
				return 0, errNoExit
			}
			return 0, fmt.Errorf("exec: %w", err)
		}
		switch typ {
		case frameStdout:
			_, _ = stdout.Write(p)
		case frameStderr:
			_, _ = stderr.Write(p)
		case frameExit:
			if len(p) != 4 {
				return 0, fmt.Errorf("exec: exit frame of %d bytes", len(p))
			}
			return int(int32(binary.BigEndian.Uint32(p))), nil //nolint:gosec // an exit code
		}
	}
}

// sendStdin copies r to the sandbox as frames, then its end.
func sendStdin(w io.Writer, r io.Reader) {
	if r != nil {
		buf := make([]byte, 32<<10)
		for {
			n, err := r.Read(buf)
			if n > 0 {
				if writeFrame(w, frameStdin, buf[:n]) != nil {
					return
				}
			}
			if err != nil {
				break
			}
		}
	}
	_ = writeFrame(w, frameStdinEOF, nil)
}

func orDiscard(w io.Writer) io.Writer {
	if w == nil {
		return io.Discard
	}
	return w
}

// Destroy removes the container (and the VM with it), the listeners and
// the directory.
func (s *sandbox) Destroy(ctx context.Context) error {
	var errs []error
	if err := s.removeContainer(ctx); err != nil {
		errs = append(errs, err)
	}
	_ = s.closeListeners()
	// a sandbox destroyed other than by a release gives its disks up
	if s.d.pool != nil && s.dir != "" {
		if err := s.d.pool.DiscardAll(s.dir); err != nil {
			errs = append(errs, err)
		}
	}
	for _, p := range []string{s.dir, s.socks} {
		if p == "" {
			continue
		}
		if err := os.RemoveAll(p); err != nil {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("firecracker: destroy: %w", err)
	}
	return nil
}

// Recover removes the containers of every sandbox that has a directory
// under Root or Sockets, destroys the sandboxes without a disk and
// returns the IDs of the ones it keeps: they sleep until Attach.
func (d *Driver) Recover(ctx context.Context) ([]string, error) {
	seen := map[string]bool{}
	var ids []string
	for _, base := range []string{d.cfg.Root, d.cfg.Sockets} {
		entries, err := os.ReadDir(base)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("firecracker: recover: %w", err)
		}
		for _, e := range entries {
			if e.IsDir() && e.Name() != cachePoolDir && validID.MatchString(e.Name()) && !seen[e.Name()] {
				seen[e.Name()] = true
				ids = append(ids, e.Name())
			}
		}
	}
	var errs []error
	var kept []string
	for _, id := range ids {
		s := &sandbox{d: d, dir: filepath.Join(d.cfg.Root, id), socks: filepath.Join(d.cfg.Sockets, id), container: "orc-sandbox-" + id}
		if _, err := os.Stat(filepath.Join(s.dir, diskName)); err == nil {
			if s.running(ctx) {
				s.syncGuest(ctx)
			}
			if err := s.removeContainer(ctx); err != nil {
				errs = append(errs, err)
				continue
			}
			if !s.hasSnapshot() { // a snapshot cut short by the restart
				_ = os.RemoveAll(s.snapshotDir())
			}
			kept = append(kept, id)
			continue
		}
		if err := s.Destroy(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	if d.pool != nil {
		dirs := make([]string, len(kept))
		for i, id := range kept {
			dirs[i] = filepath.Join(d.cfg.Root, id)
		}
		if err := d.pool.Recover(dirs); err != nil {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return kept, fmt.Errorf("firecracker: recover: %w", err)
	}
	return kept, nil
}
