//go:build linux

package firecracker

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

// fakeVsock plays Firecracker's host socket: CONNECT <port>, OK, then the
// sandbox's exec server on the same stream.
func fakeVsock(t *testing.T, dir string) {
	t.Helper()
	lis, err := net.Listen("unix", filepath.Join(dir, vsockName))
	require.NoError(t, err)
	t.Cleanup(func() { _ = lis.Close() })
	go func() {
		for {
			c, err := lis.Accept()
			if err != nil {
				return
			}
			go func() {
				br := bufio.NewReader(c)
				line, _ := br.ReadString('\n')
				if line != fmt.Sprintf("CONNECT %d\n", execPort) {
					_ = c.Close()
					return
				}
				_, _ = c.Write([]byte("OK 1073741824\n"))
				// the host writes its request only after OK, so br holds
				// nothing more than the CONNECT line
				_ = serveExec(c, testUser(t))
			}()
		}
	}()
}

// testUser is the user running the tests, so no credential is set.
func testUser(t *testing.T) *execUser {
	t.Helper()
	u, err := lookupExecUser(os.Getuid())
	require.NoError(t, err)
	return u
}

func TestLookupExecUserMissing(t *testing.T) {
	_, err := lookupExecUser(4242424)
	require.ErrorContains(t, err, "uid 4242424")
	require.ErrorContains(t, err, "image contract")
}

func TestExecProtocol(t *testing.T) {
	dir := t.TempDir()
	fakeVsock(t, dir)
	s := &sandbox{d: New(Config{}), dir: dir, socks: dir}
	ctx := context.Background()

	code, err := s.Exec(ctx, core.SandboxExec{})
	require.NoError(t, err)
	require.Equal(t, 0, code, "a ping")

	var out, errOut bytes.Buffer
	big := strings.Repeat("x", 3<<20)
	code, err = s.Exec(ctx, core.SandboxExec{
		Args:   []string{"bash", "-c", `echo "$FOO"; pwd; wc -c; echo err >&2; exit 7`},
		Env:    map[string]string{"FOO": "bar"},
		Dir:    dir,
		Stdin:  strings.NewReader(big),
		Stdout: &out, Stderr: &errOut,
	})
	require.NoError(t, err)
	require.Equal(t, 7, code)
	require.Equal(t, fmt.Sprintf("bar\n%s\n%d\n", dir, len(big)), out.String())
	require.Equal(t, "err\n", errOut.String())

	// no stdin: EOF right away
	out.Reset()
	code, err = s.Exec(ctx, core.SandboxExec{Args: []string{"cat"}, Dir: dir, Stdout: &out})
	require.NoError(t, err)
	require.Equal(t, 0, code)
	require.Empty(t, out.String())

	// a command that does not exist
	errOut.Reset()
	code, err = s.Exec(ctx, core.SandboxExec{Args: []string{"/nonexistent"}, Dir: dir, Stderr: &errOut})
	require.NoError(t, err)
	require.Equal(t, 127, code)
	require.NotEmpty(t, errOut.String())

	// cancelling kills the command (and its children)
	marker := filepath.Join(dir, "survived")
	cctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	_, err = s.Exec(cctx, core.SandboxExec{Args: []string{"bash", "-c", "sleep 1 && touch " + marker}, Dir: dir})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	time.Sleep(1200 * time.Millisecond)
	_, statErr := os.Stat(marker)
	require.True(t, os.IsNotExist(statErr), "the command was killed")
}

func TestParseForward(t *testing.T) {
	ports, err := parseForward("console=ttyS0 orc.forward=10001,10002 orc.now=5")
	require.NoError(t, err)
	require.Equal(t, []uint32{10001, 10002}, ports)
	ports, err = parseForward("console=ttyS0")
	require.NoError(t, err)
	require.Empty(t, ports)
	_, err = parseForward("orc.forward=x")
	require.Error(t, err)
}
