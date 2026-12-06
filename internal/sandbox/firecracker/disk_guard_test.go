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

func TestDefaultMinFreeDisk(t *testing.T) {
	require.EqualValues(t, 10<<30, firecracker.DefaultMinFreeDisk(100<<30)*2, "a tenth of a small partition")
	require.EqualValues(t, 5<<30, firecracker.DefaultMinFreeDisk(1<<40), "capped at 5 GiB")
}

// TestDiskGuard: Create and Wake are declined below the minimum; hibernate
// falls back to a stop; the stop is never declined.
func TestDiskGuard(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "root")
	calls := filepath.Join(dir, "calls")
	docker := filepath.Join(dir, "docker")
	script := "#!/bin/sh\necho \"$*\" >> " + calls + "\ncase \"$1\" in inspect) echo true ;; esac\n"
	require.NoError(t, os.WriteFile(docker, []byte(script), 0o700)) //nolint:gosec // test script
	require.NoError(t, os.MkdirAll(filepath.Join(root, "inst-a"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(root, "inst-a", "disk.ext4"), nil, 0o600))

	free := uint64(10 << 30)
	d := firecracker.New(firecracker.Config{
		Root: root, Sockets: filepath.Join(dir, "socks"), Docker: docker, SleepMode: firecracker.SleepHibernate,
		MemoryMiB: 2048, MinFreeDisk: 5 << 30,
		FreeDisk: func(string) (uint64, uint64, error) { return free, 100 << 30, nil },
	})
	ctx := context.Background()
	sb, err := d.Attach(ctx, core.SandboxSpec{ID: "inst-a"})
	require.NoError(t, err)
	sl := sb.(core.Sleeper)

	// the snapshot (2 GiB) leaves 8 GiB: taken
	require.NoError(t, sl.Sleep(ctx))
	b, _ := os.ReadFile(calls)
	require.Contains(t, string(b), "snapshot.sh")

	// it would leave 4 GiB: a stop
	free = 6 << 30
	require.NoError(t, os.Remove(calls))
	require.NoError(t, sl.Sleep(ctx))
	b, _ = os.ReadFile(calls)
	require.NotContains(t, string(b), "snapshot.sh")
	require.Contains(t, string(b), "rm -f")

	// below the minimum: declined, nothing started
	free = 4 << 30
	require.NoError(t, os.Remove(calls))
	require.ErrorIs(t, sl.Wake(ctx), core.ErrNoDiskSpace)
	_, err = d.Create(ctx, core.SandboxSpec{ID: "inst-b"})
	require.ErrorIs(t, err, core.ErrNoDiskSpace)
	require.NoDirExists(t, filepath.Join(root, "inst-b"))
	require.NoError(t, sl.Sleep(ctx), "a stop is never declined")
	b, _ = os.ReadFile(calls)
	require.NotContains(t, string(b), "run -d")
}
