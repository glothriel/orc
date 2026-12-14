//go:build firecracker

package firecracker_test

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/sandbox/firecracker"
)

// TestVM boots a real microVM: needs /dev/kvm, docker and the artifact
// directories ORC_FC_ROOTFS (rootfs.ext4) and ORC_FC_BOOT (vmlinux, initrd.cpio).
// go test -tags firecracker ./internal/sandbox/firecracker/
func TestVM(t *testing.T) {
	rootfs, boot := os.Getenv("ORC_FC_ROOTFS"), os.Getenv("ORC_FC_BOOT")
	if rootfs == "" || boot == "" {
		t.Skip("ORC_FC_ROOTFS and ORC_FC_BOOT (artifact directories) are not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	root := t.TempDir()
	d := firecracker.New(firecracker.Config{RootfsDir: rootfs, BootDir: boot, Runner: "orc-sandbox-runner", Root: root})
	start := time.Now()
	sb, err := d.Create(ctx, core.SandboxSpec{ID: "vmtest", Gateways: []string{"echo"}})
	require.NoError(t, err)
	t.Logf("booted in %s", time.Since(start))
	// Real bytes on the host per sandbox: on master this is the template copy,
	// with copy-on-write disks it is the sparse writable disk.
	var alloc int64
	_ = filepath.WalkDir(filepath.Join(root, "vmtest"), func(_ string, e os.DirEntry, err error) error {
		if err == nil && !e.IsDir() {
			var st syscall.Stat_t
			if syscall.Stat(filepath.Join(root, "vmtest", e.Name()), &st) == nil {
				alloc += st.Blocks * 512
			}
		}
		return nil
	})
	t.Logf("sandbox dir allocated %d MiB", alloc>>20)
	defer func() { require.NoError(t, sb.Destroy(context.Background())) }()

	// a gateway: an HTTP server on the host side, reached from inside
	lis, addr, err := sb.Listen("echo")
	require.NoError(t, err)
	require.Equal(t, "127.0.0.1:10001", addr)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_, _ = w.Write(append([]byte("host got: "), b...))
	}), ReadHeaderTimeout: time.Second}
	go func() { _ = srv.Serve(lis) }()
	defer func() { _ = srv.Close() }()

	var out bytes.Buffer
	code, err := sb.Exec(ctx, core.SandboxExec{
		Args:   []string{"bash", "-c", `set -e; uname -r; cat | curl -sS --data-binary @- http://` + addr + `/; echo; date +%Y; docker info --format '{{.ServerVersion}}' >/dev/null && echo docker-ok`},
		Stdin:  bytes.NewBufferString("from stdin"),
		Stdout: &out, Stderr: &out,
	})
	require.NoError(t, err, out.String())
	require.Equal(t, 0, code, out.String())
	t.Log(out.String())
	sc := bufio.NewScanner(&out)
	var lines []string
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	require.Contains(t, lines, "host got: from stdin")
	require.Contains(t, lines, time.Now().Format("2006"), "the sandbox has the host's time")
	require.Contains(t, lines, "docker-ok")

	// commands run as the unprivileged user orc
	out.Reset()
	code, err = sb.Exec(ctx, core.SandboxExec{
		Args: []string{"bash", "-c", `set -e; echo "$(id -u):$(id -g)"; echo "$HOME"; pwd; id -nG | tr ' ' '\n' | grep -x docker;
sudo -n true; docker info >/dev/null 2>&1; touch /home/orc/w; echo seeded-owner:$(stat -c %u:%g /home/orc)`},
		Stdout: &out, Stderr: &out,
	})
	require.NoError(t, err, out.String())
	require.Equal(t, 0, code, out.String())
	require.Equal(t, "1000:1000\n/home/orc\n/home/orc\ndocker\nseeded-owner:1000:1000\n", out.String())
}

// TestVMHibernate: a process started before a hibernate still runs after the
// wake, the snapshot is gone, and a gateway is reachable again.
func TestVMHibernate(t *testing.T) {
	rootfs, boot := os.Getenv("ORC_FC_ROOTFS"), os.Getenv("ORC_FC_BOOT")
	if rootfs == "" || boot == "" {
		t.Skip("ORC_FC_ROOTFS and ORC_FC_BOOT (artifact directories) are not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	root := t.TempDir()
	d := firecracker.New(firecracker.Config{RootfsDir: rootfs, BootDir: boot, Runner: "orc-sandbox-runner", Root: root, SleepMode: firecracker.SleepHibernate})
	sb, err := d.Create(ctx, core.SandboxSpec{ID: "vmhib", Gateways: []string{"echo"}})
	require.NoError(t, err)
	defer func() { require.NoError(t, sb.Destroy(context.Background())) }()
	run := func(script string) string {
		var out bytes.Buffer
		code, err := sb.Exec(ctx, core.SandboxExec{Args: []string{"bash", "-c", script}, Stdout: &out, Stderr: &out})
		require.NoError(t, err, out.String())
		require.Equal(t, 0, code, out.String())
		return out.String()
	}
	// setsid before the exec ends: sandboxd kills the exec's process group
	run(`setsid nohup sleep 3600 >/dev/null 2>&1 </dev/null & echo $! > /tmp/pid; sleep 1`)

	sl := sb.(core.Sleeper)
	require.NoError(t, sl.Sleep(ctx))
	require.FileExists(t, filepath.Join(root, "vmhib", "snapshot", "state"))
	require.NoError(t, sl.Wake(ctx))
	require.NoDirExists(t, filepath.Join(root, "vmhib", "snapshot"))
	require.Contains(t, run(`kill -0 "$(cat /tmp/pid)" && echo alive`), "alive")

	lis, addr, err := sb.Listen("echo")
	require.NoError(t, err)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("pong")) }), ReadHeaderTimeout: time.Second}
	go func() { _ = srv.Serve(lis) }()
	defer func() { _ = srv.Close() }()
	require.Contains(t, run(`curl -sS http://`+addr+`/`), "pong")
}
