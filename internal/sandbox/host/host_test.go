package host_test

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/sandbox/host"
)

func TestHostSandbox(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	_, err := host.Driver{Root: root}.Create(ctx, core.SandboxSpec{ID: "../x"})
	require.Error(t, err)

	sb, err := host.Driver{Root: root}.Create(ctx, core.SandboxSpec{ID: "sb1", Services: []string{"git"}})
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
