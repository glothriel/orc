//go:build linux

package firecracker

import (
	"bufio"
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
	"os/user"
	"sort"
	"strconv"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

// sandboxdEnv is the base environment of commands in the sandbox.
var sandboxdEnv = []string{ //nolint:gochecknoglobals // constant list
	"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
	"LANG=C.UTF-8", "TERM=dumb",
}

// sandboxUID is the user every command of the sandbox runs as, the user
// `orc` of the sandbox image.
const sandboxUID = 1000

// execUser is the user commands run as: its ids, groups and home.
type execUser struct {
	uid, gid uint32
	groups   []uint32
	name     string
	home     string
}

// lookupExecUser reads the user with the given uid from the guest's passwd.
func lookupExecUser(uid int) (*execUser, error) {
	u, err := user.LookupId(strconv.Itoa(uid))
	if err != nil {
		return nil, fmt.Errorf("the sandbox image has no user with uid %d (the image contract: user orc, uid 1000, home /home/orc, group docker, passwordless sudo): %w", uid, err)
	}
	gid, err := strconv.ParseUint(u.Gid, 10, 32)
	if err != nil {
		return nil, fmt.Errorf("gid %q of uid %d: %w", u.Gid, uid, err)
	}
	gids, err := u.GroupIds()
	if err != nil {
		return nil, fmt.Errorf("groups of uid %d: %w", uid, err)
	}
	eu := &execUser{uid: uint32(uid), gid: uint32(gid), name: u.Username, home: u.HomeDir} //nolint:gosec // uid is a small constant
	for _, g := range gids {
		n, err := strconv.ParseUint(g, 10, 32)
		if err != nil {
			return nil, fmt.Errorf("group %q of uid %d: %w", g, uid, err)
		}
		eu.groups = append(eu.groups, uint32(n))
	}
	return eu, nil
}

// ServeSandboxd is orc-sandboxd, run by the sandbox's init once dockerd is up:
// it forwards the services of the kernel command line and runs the
// host's commands until ctx is done.
func ServeSandboxd(ctx context.Context, cmdline string, logger *slog.Logger) error {
	eu, err := lookupExecUser(sandboxUID)
	if err != nil {
		return err
	}
	ports, err := parseForward(cmdline)
	if err != nil {
		return err
	}
	for _, p := range ports {
		var lc net.ListenConfig
		lis, err := lc.Listen(ctx, "tcp", fmt.Sprintf("127.0.0.1:%d", p))
		if err != nil {
			return fmt.Errorf("forward %d: %w", p, err)
		}
		go forward(ctx, lis, p, logger)
	}
	lis, err := listenVsock(execPort)
	if err != nil {
		return err
	}
	go func() { <-ctx.Done(); _ = lis.Close() }()
	logger.Info("orc-sandboxd ready", "forward", ports)
	for {
		c, err := lis.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		go func() {
			if err := serveExec(c, eu); err != nil {
				logger.Warn("exec", "error", err)
			}
		}()
	}
}

// forward connects every connection on lis to the host's vsock port.
func forward(ctx context.Context, lis net.Listener, port uint32, logger *slog.Logger) {
	go func() { <-ctx.Done(); _ = lis.Close() }()
	for {
		c, err := lis.Accept()
		if err != nil {
			return
		}
		tc, ok := c.(*net.TCPConn)
		if !ok {
			_ = c.Close()
			continue
		}
		go func() {
			v, err := dialVsock(hostCID, port)
			if err != nil {
				logger.Warn("forward", "port", port, "error", err)
				_ = tc.Close()
				return
			}
			pipe(tc, v)
		}()
	}
}

// halfCloser is a stream whose write side closes alone.
type halfCloser interface {
	io.ReadWriteCloser
	CloseWrite() error
}

// pipe copies both ways, closing each write side at the other's EOF.
func pipe(a, b halfCloser) {
	var wg sync.WaitGroup
	wg.Add(2)
	cp := func(dst, src halfCloser) {
		defer wg.Done()
		_, _ = io.Copy(dst, src)
		_ = dst.CloseWrite()
	}
	go cp(a, b)
	go cp(b, a)
	wg.Wait()
	_ = a.Close()
	_ = b.Close()
}

// serveExec runs one command of the host.
func serveExec(c io.ReadWriteCloser, eu *execUser) error {
	defer func() { _ = c.Close() }()
	br := bufio.NewReader(c)
	line, err := br.ReadBytes('\n')
	if err != nil {
		return fmt.Errorf("exec request: %w", err)
	}
	var req execRequest
	if err := json.Unmarshal(line, &req); err != nil {
		return fmt.Errorf("exec request: %w", err)
	}
	var wmu sync.Mutex
	send := func(typ byte, p []byte) error {
		wmu.Lock()
		defer wmu.Unlock()
		return writeFrame(c, typ, p)
	}
	exit := func(code int) error {
		var b [4]byte
		binary.BigEndian.PutUint32(b[:], uint32(int32(code))) //nolint:gosec // exit codes fit
		return send(frameExit, b[:])
	}
	if len(req.Args) == 0 {
		return exit(0) // a ping: the sandbox is ready
	}
	cmd := exec.Command(req.Args[0], req.Args[1:]...) //nolint:gosec // the host's command
	cmd.Dir = req.Dir
	if cmd.Dir == "" {
		cmd.Dir = eu.home
	}
	cmd.Env = append([]string{"HOME=" + eu.home, "USER=" + eu.name, "LOGNAME=" + eu.name}, sandboxdEnv...)
	keys := make([]string, 0, len(req.Env))
	for k := range req.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		cmd.Env = append(cmd.Env, k+"="+req.Env[k])
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if uint32(os.Getuid()) != eu.uid || uint32(os.Getgid()) != eu.gid { //nolint:gosec // ids fit
		cmd.SysProcAttr.Credential = &syscall.Credential{Uid: eu.uid, Gid: eu.gid, Groups: eu.groups}
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("exec: %w", err)
	}
	cmd.Stdout = frameWriterFunc(func(p []byte) error { return send(frameStdout, p) })
	cmd.Stderr = frameWriterFunc(func(p []byte) error { return send(frameStderr, p) })
	if err := cmd.Start(); err != nil {
		_ = send(frameStderr, []byte(err.Error()+"\n"))
		return exit(127)
	}
	// Frames from the host: stdin, its end, or the stream's end, which
	// kills the command's process group.
	go func() {
		for {
			typ, p, err := readFrame(br)
			if err != nil {
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
				_ = stdin.Close()
				return
			}
			switch typ {
			case frameStdin:
				_, _ = stdin.Write(p)
			case frameStdinEOF:
				_ = stdin.Close()
			}
		}
	}()
	err = cmd.Wait()
	code := 0
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee):
		code = ee.ExitCode()
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			code = 128 + int(ws.Signal())
		}
	case err != nil:
		return fmt.Errorf("exec: %w", err)
	}
	return exit(code)
}

// frameWriterFunc adapts a frame sender to io.Writer.
type frameWriterFunc func(p []byte) error

func (f frameWriterFunc) Write(p []byte) (int, error) {
	for off := 0; off < len(p); off += maxFrame {
		if err := f(p[off:min(off+maxFrame, len(p))]); err != nil {
			return off, err
		}
	}
	return len(p), nil
}

// vsockConn is a connected vsock stream.
type vsockConn struct {
	f  *os.File
	fd int
}

func (v *vsockConn) Read(p []byte) (int, error)  { return v.f.Read(p) }                       //nolint:wrapcheck // a stream
func (v *vsockConn) Write(p []byte) (int, error) { return v.f.Write(p) }                      //nolint:wrapcheck // a stream
func (v *vsockConn) Close() error                { return v.f.Close() }                       //nolint:wrapcheck // a stream
func (v *vsockConn) CloseWrite() error           { return unix.Shutdown(v.fd, unix.SHUT_WR) } //nolint:wrapcheck // a stream

func dialVsock(cid, port uint32) (*vsockConn, error) {
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("vsock: %w", err)
	}
	if err := unix.Connect(fd, &unix.SockaddrVM{CID: cid, Port: port}); err != nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("vsock connect %d:%d: %w", cid, port, err)
	}
	return &vsockConn{f: os.NewFile(uintptr(fd), "vsock"), fd: fd}, nil
}

// vsockListener accepts vsock streams.
type vsockListener struct{ fd int }

func listenVsock(port uint32) (*vsockListener, error) {
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("vsock: %w", err)
	}
	if err := unix.Bind(fd, &unix.SockaddrVM{CID: unix.VMADDR_CID_ANY, Port: port}); err != nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("vsock bind %d: %w", port, err)
	}
	if err := unix.Listen(fd, 64); err != nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("vsock listen %d: %w", port, err)
	}
	return &vsockListener{fd: fd}, nil
}

func (l *vsockListener) Accept() (*vsockConn, error) {
	nfd, _, err := unix.Accept4(l.fd, unix.SOCK_CLOEXEC)
	if err != nil {
		return nil, fmt.Errorf("vsock accept: %w", err)
	}
	return &vsockConn{f: os.NewFile(uintptr(nfd), "vsock"), fd: nfd}, nil
}

// Close stops a pending Accept (shutdown) and closes the socket.
func (l *vsockListener) Close() error {
	_ = unix.Shutdown(l.fd, unix.SHUT_RDWR)
	return unix.Close(l.fd) //nolint:wrapcheck // closing
}
