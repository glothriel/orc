//go:build linux

package firecracker_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/sandbox/firecracker"
)

// TestCreateDrives: the template is the read-only root drive, the second
// drive is a sparse writable disk of the configured size, and nothing is
// copied.
func TestCreateDrives(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "out")
	require.NoError(t, os.MkdirAll(out, 0o700))
	docker := filepath.Join(dir, "docker")
	script := `#!/bin/sh
if [ "$1" = run ]; then
  prev=
  for a in "$@"; do
    case "$prev$a" in -v*:/vm) d=${a%:/vm};; esac
    prev=; [ "$a" = -v ] && prev=-v
  done
  cp "$d/config.json" ` + out + `/config.json
  stat -c '%s %b' "$d/disk.ext4" > ` + out + `/disk
  ls "$d" > ` + out + `/ls
elif [ "$1" = inspect ]; then
  echo false
fi
`
	require.NoError(t, os.WriteFile(docker, []byte(script), 0o700)) //nolint:gosec // test script
	d := firecracker.New(firecracker.Config{
		RootfsDir: filepath.Join(dir, "sandbox"), BootDir: filepath.Join(dir, "init"), Root: filepath.Join(dir, "root"), Sockets: filepath.Join(dir, "socks"),
		Docker: docker, DiskSizeGiB: 1, BootTimeout: time.Second,
	})
	_, err := d.Create(context.Background(), core.SandboxSpec{ID: "inst-a"})
	require.Error(t, err) // no sandbox answers

	b, err := os.ReadFile(filepath.Join(out, "config.json"))
	require.NoError(t, err)
	var vc struct {
		BootSource struct {
			Kernel   string `json:"kernel_image_path"`
			Initrd   string `json:"initrd_path"`
			BootArgs string `json:"boot_args"`
		} `json:"boot-source"`
		Drives []struct {
			ID       string `json:"drive_id"`
			Path     string `json:"path_on_host"`
			Root     bool   `json:"is_root_device"`
			ReadOnly bool   `json:"is_read_only"`
		} `json:"drives"`
	}
	require.NoError(t, json.Unmarshal(b, &vc))
	require.Len(t, vc.Drives, 2)
	require.Equal(t, "/boot/vmlinux", vc.BootSource.Kernel)
	require.Equal(t, "/boot/initrd.cpio", vc.BootSource.Initrd)
	require.NotContains(t, vc.BootSource.BootArgs, "init=")
	require.NotContains(t, vc.BootSource.BootArgs, "root=")
	require.Equal(t, "/rootfs/rootfs.ext4", vc.Drives[0].Path)
	require.False(t, vc.Drives[0].Root)
	require.True(t, vc.Drives[0].ReadOnly)
	require.Equal(t, "/vm/disk.ext4", vc.Drives[1].Path)
	require.False(t, vc.Drives[1].Root)
	require.False(t, vc.Drives[1].ReadOnly)

	disk, err := os.ReadFile(filepath.Join(out, "disk"))
	require.NoError(t, err)
	require.Equal(t, "1073741824 0\n", string(disk)) // 1 GiB apparent, no blocks
	ls, err := os.ReadFile(filepath.Join(out, "ls"))
	require.NoError(t, err)
	require.Equal(t, "config.json\ndisk.ext4\nimage\n", string(ls))
	require.NoDirExists(t, filepath.Join(dir, "root", "inst-a")) // failed create cleans up
}
