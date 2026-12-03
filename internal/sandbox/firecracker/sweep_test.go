//go:build linux

package firecracker_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/sandbox/firecracker"
)

// TestSweep: the sandboxes with a directory left under Root or Sockets
// lose their containers, disks and sockets.
func TestSweep(t *testing.T) {
	dir := t.TempDir()
	root, socks := filepath.Join(dir, "root"), filepath.Join(dir, "socks")
	calls := filepath.Join(dir, "calls")
	docker := filepath.Join(dir, "docker")
	require.NoError(t, os.WriteFile(docker, []byte("#!/bin/sh\necho \"$*\" >> "+calls+"\n"), 0o700)) //nolint:gosec // test script
	for _, p := range []string{filepath.Join(root, "inst-a"), filepath.Join(socks, "inst-a"), filepath.Join(socks, "inst-b"), filepath.Join(root, "Not_Ours")} {
		require.NoError(t, os.MkdirAll(p, 0o700))
	}
	d := firecracker.New(firecracker.Config{Root: root, Sockets: socks, Docker: docker})
	ids, err := d.Sweep(context.Background())
	require.NoError(t, err)
	require.Equal(t, []string{"inst-a", "inst-b"}, ids)
	b, err := os.ReadFile(calls)
	require.NoError(t, err)
	require.Equal(t, "rm -f orc-sandbox-inst-a\nrm -f orc-sandbox-inst-b\n", string(b))
	for _, p := range []string{filepath.Join(root, "inst-a"), filepath.Join(socks, "inst-a"), filepath.Join(socks, "inst-b")} {
		require.NoDirExists(t, p)
	}
	require.DirExists(t, filepath.Join(root, "Not_Ours"))

	ids, err = firecracker.New(firecracker.Config{Root: filepath.Join(dir, "none"), Sockets: filepath.Join(dir, "none2"), Docker: docker}).Sweep(context.Background())
	require.NoError(t, err)
	require.Empty(t, ids)
}
