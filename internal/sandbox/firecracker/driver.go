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
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"orc/internal/core"
)

// Config is the driver's setup.
type Config struct {
	// RootfsDir holds rootfs.ext4, the sandbox's filesystem (a sandbox-rootfs artifact).
	RootfsDir string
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
}

// Driver creates Firecracker sandboxes.
type Driver struct{ cfg Config }

var _ core.SandboxDriver = (*Driver)(nil)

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
	return &Driver{cfg: cfg}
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

// Create boots a VM and waits until its sandbox serves commands.
func (d *Driver) Create(ctx context.Context, spec core.SandboxSpec) (core.Sandbox, error) {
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
	s := &sandbox{d: d, dir: dir, socks: socks, container: "orc-sandbox-" + spec.ID, ports: map[string]uint32{}, listeners: map[string]net.Listener{}}
	ok := false
	defer func() {
		if !ok {
			_ = s.Destroy(context.WithoutCancel(ctx))
		}
	}()
	// The host side of each service: Firecracker connects a sandbox's
	// connection to vsock port P to the socket <uds_path>_P.
	ports := make([]string, 0, len(spec.Services))
	for i, svc := range spec.Services {
		p := uint32(firstServicePort + i) //nolint:gosec // a handful of services
		lis, err := net.Listen("unix", filepath.Join(socks, fmt.Sprintf("%s_%d", vsockName, p)))
		if err != nil {
			return nil, fmt.Errorf("firecracker: service %s: %w", svc, err)
		}
		s.ports[svc], s.listeners[svc] = p, lis
		ports = append(ports, strconv.Itoa(int(p)))
	}
	// The writable disk is sparse and unformatted: the sandbox formats it.
	if err := createSparse(filepath.Join(dir, diskName), int64(d.cfg.DiskSizeGiB)<<30); err != nil {
		return nil, fmt.Errorf("firecracker: disk: %w", err)
	}
	var vc vmConfig
	vc.BootSource.Kernel = bootMount + "/vmlinux"
	vc.BootSource.Initrd = bootMount + "/initrd.cpio"
	vc.BootSource.BootArgs = fmt.Sprintf("console=ttyS0 reboot=k panic=1 pci=off quiet %s=%s %s=%d",
		paramForward, strings.Join(ports, ","), paramNow, time.Now().Unix())
	// The rootfs is vda (read-only, shared, not the root device: the initrd
	// mounts it), the writable disk is vdb.
	vc.Drives = append(vc.Drives,
		vmDrive{ID: "rootfs", Path: rootfsMount + "/rootfs.ext4", ReadOnly: true},
		vmDrive{ID: "disk", Path: vmDir + "/" + diskName})
	vc.Machine.VCPUs, vc.Machine.MemMiB = d.cfg.VCPUs, d.cfg.MemoryMiB
	vc.Network = append(vc.Network, struct {
		ID  string `json:"iface_id"`
		Dev string `json:"host_dev_name"`
		MAC string `json:"guest_mac"`
	}{ID: "eth0", Dev: "tap0", MAC: "06:00:ac:10:00:02"})
	vc.Vsock.CID, vc.Vsock.Path = sandboxCID, sockDir+"/"+vsockName
	b, err := json.MarshalIndent(vc, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("firecracker: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), b, 0o600); err != nil {
		return nil, fmt.Errorf("firecracker: %w", err)
	}
	rootfs, err := filepath.Abs(d.cfg.RootfsDir)
	if err != nil {
		return nil, fmt.Errorf("firecracker: %w", err)
	}
	boot, err := filepath.Abs(d.cfg.BootDir)
	if err != nil {
		return nil, fmt.Errorf("firecracker: %w", err)
	}
	run := exec.CommandContext(ctx, d.cfg.Docker, "run", "-d", "--name", s.container, //nolint:gosec // configured docker command
		"--device", "/dev/kvm", "--device", "/dev/net/tun", "--cap-add", "NET_ADMIN",
		"-v", dir+":"+vmDir, "-v", socks+":"+sockDir, "-v", rootfs+":"+rootfsMount+":ro", "-v", boot+":"+bootMount+":ro", d.cfg.Runner)
	if out, err := run.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("firecracker: docker run: %w: %s", err, out)
	}
	if err := s.waitReady(ctx); err != nil {
		return nil, err
	}
	ok = true
	return s, nil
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
	mu        sync.Mutex
	listeners map[string]net.Listener
}

// Listen returns the service's socket; inside it is 127.0.0.1:<port>.
func (s *sandbox) Listen(service string) (net.Listener, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	lis, ok := s.listeners[service]
	if !ok {
		return nil, "", fmt.Errorf("firecracker: service %s is not in the spec", service)
	}
	return lis, fmt.Sprintf("127.0.0.1:%d", s.ports[service]), nil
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
	out, err := exec.CommandContext(context.WithoutCancel(ctx), s.d.cfg.Docker, "rm", "-f", s.container).CombinedOutput() //nolint:gosec // configured docker command
	if err != nil && !bytes.Contains(out, []byte("No such container")) {
		errs = append(errs, fmt.Errorf("docker rm: %w: %s", err, out))
	}
	s.mu.Lock()
	for _, l := range s.listeners {
		_ = l.Close()
	}
	s.listeners = map[string]net.Listener{}
	s.mu.Unlock()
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

// Sweep destroys the sandboxes that have a directory under Root or
// Sockets: their containers, disks and sockets.
func (d *Driver) Sweep(ctx context.Context) ([]string, error) {
	seen := map[string]bool{}
	var ids []string
	for _, base := range []string{d.cfg.Root, d.cfg.Sockets} {
		entries, err := os.ReadDir(base)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("firecracker: sweep: %w", err)
		}
		for _, e := range entries {
			if e.IsDir() && validID.MatchString(e.Name()) && !seen[e.Name()] {
				seen[e.Name()] = true
				ids = append(ids, e.Name())
			}
		}
	}
	var errs []error
	for _, id := range ids {
		s := &sandbox{d: d, dir: filepath.Join(d.cfg.Root, id), socks: filepath.Join(d.cfg.Sockets, id), container: "orc-sandbox-" + id}
		if err := s.Destroy(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return ids, fmt.Errorf("firecracker: sweep: %w", err)
	}
	return ids, nil
}
