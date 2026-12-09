package host_test

import (
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/sandbox/host"
)

func TestHostSandbox(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	_, err := host.Driver{Root: root}.Create(ctx, core.SandboxSpec{ID: "../x"})
	require.Error(t, err)

	sb, err := host.Driver{Root: root}.Create(ctx, core.SandboxSpec{ID: "sb1", Gateways: []string{"git"}})
	require.NoError(t, err)
	dir := filepath.Join(root, "sb1")
	require.DirExists(t, dir)

	_, _, err = sb.Listen("anthropic")
	require.ErrorContains(t, err, "not in the spec")
	lis, addr, err := sb.Listen("git")
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(addr, "127.0.0.1:"))
	go func() {
		c, err := lis.Accept()
		if err == nil {
			_, _ = c.Write([]byte("hi"))
			_ = c.Close()
		}
	}()

	var out, errOut bytes.Buffer
	code, err := sb.Exec(ctx, core.SandboxExec{
		Args:   []string{"bash", "-c", `pwd; echo "$X"; read l; echo "$l"; exec 3<>/dev/tcp/${ADDR%:*}/${ADDR#*:}; cat <&3; echo oops >&2; exit 3`},
		Env:    map[string]string{"X": "from-env", "ADDR": addr},
		Stdin:  strings.NewReader("from-stdin\n"),
		Stdout: &out, Stderr: &errOut,
	})
	require.NoError(t, err)
	require.Equal(t, 3, code)
	require.Equal(t, dir+"\nfrom-env\nfrom-stdin\nhi", out.String())
	require.Equal(t, "oops\n", errOut.String())

	_, err = sb.Exec(ctx, core.SandboxExec{Args: []string{"/nonexistent"}})
	require.Error(t, err)

	require.NoError(t, sb.Destroy(ctx))
	_, err = os.Stat(dir)
	require.True(t, os.IsNotExist(err))
	_, err = net.Dial("tcp", addr) //nolint:noctx // test
	require.Error(t, err)
}

func TestHostExecDoesNotWaitForStdin(t *testing.T) {
	ctx := context.Background()
	sb, err := host.Driver{Root: t.TempDir()}.Create(ctx, core.SandboxSpec{ID: "sb1"})
	require.NoError(t, err)
	defer func() { _ = sb.Destroy(ctx) }()
	pr, pw := io.Pipe()
	defer func() { _ = pw.Close() }()
	done := make(chan int)
	go func() {
		code, err := sb.Exec(ctx, core.SandboxExec{Args: []string{"bash", "-c", "read l; exit 5"}, Stdin: pr})
		assert.NoError(t, err)
		done <- code
	}()
	_, err = pw.Write([]byte("one line\n"))
	require.NoError(t, err)
	select {
	case code := <-done:
		require.Equal(t, 5, code)
	case <-time.After(10 * time.Second):
		t.Fatal("Exec waits for stdin to end")
	}
}

func TestHostExecCancelKillsChildren(t *testing.T) {
	sb, err := host.Driver{Root: t.TempDir()}.Create(context.Background(), core.SandboxSpec{ID: "sb1"})
	require.NoError(t, err)
	defer func() { _ = sb.Destroy(context.Background()) }()
	ctx, cancel := context.WithCancel(context.Background())
	pidFile := filepath.Join(t.TempDir(), "pid")
	go func() {
		for {
			if b, err := os.ReadFile(pidFile); err == nil && len(b) > 0 {
				cancel()
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	start := time.Now()
	_, err = sb.Exec(ctx, core.SandboxExec{Args: []string{"bash", "-c", "sleep 300 & echo $! > " + pidFile + "; wait"}})
	require.ErrorIs(t, err, context.Canceled)
	require.Less(t, time.Since(start), 10*time.Second)
	b, err := os.ReadFile(pidFile)
	require.NoError(t, err)
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	require.NoError(t, err)
	require.Eventually(t, func() bool { return syscall.Kill(pid, 0) != nil }, 5*time.Second, 20*time.Millisecond, "the child is killed")
}

// TestHostRecover: Recover removes the sandboxes a previous process left.
func TestHostRecover(t *testing.T) {
	ctx := context.Background()
	root := filepath.Join(t.TempDir(), "sandboxes")
	ids, err := host.Driver{Root: root}.Recover(ctx)
	require.NoError(t, err)
	require.Empty(t, ids, "no root yet")
	for _, id := range []string{"a", "b"} {
		sb, err := host.Driver{Root: root}.Create(ctx, core.SandboxSpec{ID: id})
		require.NoError(t, err)
		_, err = sb.Exec(ctx, core.SandboxExec{Args: []string{"touch", "f"}})
		require.NoError(t, err)
	}
	ids, err = host.Driver{Root: root}.Recover(ctx)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"a", "b"}, ids)
	entries, err := os.ReadDir(root)
	require.NoError(t, err)
	require.Empty(t, entries)
}

// TestHostAttach: there is nothing to attach.
func TestHostAttach(t *testing.T) {
	_, err := host.Driver{Root: t.TempDir()}.Attach(context.Background(), core.SandboxSpec{ID: "a"})
	require.ErrorIs(t, err, core.ErrSandboxGone)
}
