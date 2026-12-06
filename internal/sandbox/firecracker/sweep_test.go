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

// TestRecover: the sandboxes with a directory left under Root or Sockets
// lose their containers, disks and sockets.
func TestRecover(t *testing.T) {
	dir := t.TempDir()
	root, socks := filepath.Join(dir, "root"), filepath.Join(dir, "socks")
	calls := filepath.Join(dir, "calls")
	docker := filepath.Join(dir, "docker")
	require.NoError(t, os.WriteFile(docker, []byte("#!/bin/sh\necho \"$*\" >> "+calls+"\n"), 0o700)) //nolint:gosec // test script
	for _, p := range []string{filepath.Join(root, "inst-a"), filepath.Join(socks, "inst-a"), filepath.Join(socks, "inst-b"), filepath.Join(root, "Not_Ours")} {
		require.NoError(t, os.MkdirAll(p, 0o700))
	}
	require.NoError(t, os.WriteFile(filepath.Join(root, "inst-a", "disk.ext4"), nil, 0o600))
	d := firecracker.New(firecracker.Config{Root: root, Sockets: socks, Docker: docker})
	ids, err := d.Recover(context.Background())
	require.NoError(t, err)
	require.Equal(t, []string{"inst-a"}, ids, "inst-b has no disk")
	b, err := os.ReadFile(calls)
	require.NoError(t, err)
	require.Equal(t, "inspect -f {{.State.Running}} orc-sandbox-inst-a\nrm -f orc-sandbox-inst-a\nrm -f orc-sandbox-inst-b\n", string(b), "a VM that runs is synced first")
	require.FileExists(t, filepath.Join(root, "inst-a", "disk.ext4"))
	require.NoDirExists(t, filepath.Join(socks, "inst-b"))

	_, err = d.Attach(context.Background(), core.SandboxSpec{ID: "inst-b"})
	require.ErrorIs(t, err, core.ErrSandboxGone)
	sb, err := d.Attach(context.Background(), core.SandboxSpec{ID: "inst-a", Services: []string{"svc"}})
	require.NoError(t, err)
	_, addr, err := sb.Listen("svc")
	require.NoError(t, err)
	require.NotEmpty(t, addr)
	require.NoError(t, sb.Destroy(context.Background()))
	require.NoDirExists(t, filepath.Join(root, "inst-a"))
	require.DirExists(t, filepath.Join(root, "Not_Ours"))

	ids, err = firecracker.New(firecracker.Config{Root: filepath.Join(dir, "none"), Sockets: filepath.Join(dir, "none2"), Docker: docker}).Recover(context.Background())
	require.NoError(t, err)
	require.Empty(t, ids)
}
