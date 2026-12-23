//go:build linux

package firecracker_test

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/sandbox/firecracker"
)

// TestDaemonTokenKept: the token is on the kernel command line of the config
// and a later Attach (a worker restart) returns the stored one.
func TestDaemonTokenKept(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "root")
	sb := filepath.Join(root, "inst-a")
	require.NoError(t, os.MkdirAll(sb, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(sb, "disk.ext4"), nil, 0o600))
	d := firecracker.New(firecracker.Config{
		Root: root, Sockets: filepath.Join(dir, "socks"), RootfsDir: "/img/default",
		FreeDisk: func(string) (uint64, uint64, error) { return 1 << 40, 1 << 41, nil },
	})
	ctx := context.Background()

	// no token yet: the spec's token is stored
	got, err := d.Attach(ctx, core.SandboxSpec{ID: "inst-a", Gateways: []string{"g"}, DaemonToken: "tok1"})
	require.NoError(t, err)
	require.Equal(t, "tok1", got.(core.DaemonTokener).DaemonToken())
	cfg, err := os.ReadFile(filepath.Join(sb, "config.json"))
	require.NoError(t, err)
	require.Contains(t, string(cfg), "orc.daemon-token=tok1")
	require.NoError(t, got.Destroy(ctx))

	// the stored token wins over a new one
	require.NoError(t, os.MkdirAll(sb, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(sb, "disk.ext4"), nil, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(sb, "daemon-token"), []byte("tok1\n"), 0o600))
	got, err = d.Attach(ctx, core.SandboxSpec{ID: "inst-a", Gateways: []string{"g"}, DaemonToken: "tok2"})
	require.NoError(t, err)
	require.Equal(t, "tok1", got.(core.DaemonTokener).DaemonToken())
	cfg, err = os.ReadFile(filepath.Join(sb, "config.json"))
	require.NoError(t, err)
	require.Contains(t, string(cfg), "orc.daemon-token=tok1")
}

// TestStage2EntrancePort: dockerd's HTTPS_PROXY in stage2 names core.EntrancePort
// and the daemon token parameter.
func TestStage2EntrancePort(t *testing.T) {
	b, err := os.ReadFile("../../../images/firecracker/boot/stage2")
	require.NoError(t, err)
	m := regexp.MustCompile(`HTTPS_PROXY="http://daemon:\$\{daemon_token\}@127\.0\.0\.1:(\d+)"`).FindSubmatch(b)
	require.NotNil(t, m, "stage2 sets HTTPS_PROXY with the daemon token")
	require.Equal(t, strconv.Itoa(core.EntrancePort), string(m[1]))
	require.Contains(t, string(b), "orc.daemon-token=")
	require.Contains(t, string(b), "NO_PROXY=127.0.0.1,localhost,::1")
}
