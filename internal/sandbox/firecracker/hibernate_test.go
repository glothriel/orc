//go:build linux

package firecracker_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/sandbox/firecracker"
)

// TestHibernateSleep: in hibernate mode Sleep runs the snapshot script in the
// running container before removing it; a failed snapshot is an error and
// leaves no snapshot; Recover keeps a complete snapshot and drops a partial one.
func TestHibernateSleep(t *testing.T) {
	dir := t.TempDir()
	root, socks := filepath.Join(dir, "root"), filepath.Join(dir, "socks")
	calls := filepath.Join(dir, "calls")
	docker := filepath.Join(dir, "docker")
	script := `#!/bin/sh
echo "$*" >> ` + calls + `
case "$1" in
inspect) echo true ;;
exec)
  if [ -e ` + dir + `/fail ]; then echo boom; exit 1; fi
  touch ` + root + `/inst-a/snapshot/state ` + root + `/inst-a/snapshot/mem ;;
esac
`
	require.NoError(t, os.WriteFile(docker, []byte(script), 0o700)) //nolint:gosec // test script
	require.NoError(t, os.MkdirAll(filepath.Join(root, "inst-a"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(root, "inst-a", "disk.ext4"), nil, 0o600))
	d := firecracker.New(firecracker.Config{Root: root, Sockets: socks, Docker: docker, SleepMode: firecracker.SleepHibernate,
		FreeDisk: func(string) (uint64, uint64, error) { return 1 << 40, 1 << 41, nil }})
	sb, err := d.Attach(context.Background(), core.SandboxSpec{ID: "inst-a"})
	require.NoError(t, err)
	sl, ok := sb.(core.Sleeper)
	require.True(t, ok)

	require.NoError(t, os.WriteFile(filepath.Join(dir, "fail"), nil, 0o600))
	require.ErrorContains(t, sl.Sleep(context.Background()), "boom")
	require.NoDirExists(t, filepath.Join(root, "inst-a", "snapshot"))

	require.NoError(t, os.Remove(filepath.Join(dir, "fail")))
	require.NoError(t, sl.Sleep(context.Background()))
	require.FileExists(t, filepath.Join(root, "inst-a", "snapshot", "state"))
	b, err := os.ReadFile(calls)
	require.NoError(t, err)
	require.Contains(t, string(b), "exec orc-sandbox-inst-a /usr/local/bin/snapshot.sh\nrm -f orc-sandbox-inst-a\n")

	ids, err := d.Recover(context.Background())
	require.NoError(t, err)
	require.Equal(t, []string{"inst-a"}, ids)
	require.FileExists(t, filepath.Join(root, "inst-a", "snapshot", "mem"), "a complete snapshot is kept")

	require.NoError(t, os.Remove(filepath.Join(root, "inst-a", "snapshot", "state")))
	_, err = d.Recover(context.Background())
	require.NoError(t, err)
	require.NoDirExists(t, filepath.Join(root, "inst-a", "snapshot"), "a partial snapshot is dropped")
}
