//go:build linux

package firecracker_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/sandbox/firecracker"
)

func TestSwitchImage(t *testing.T) {
	dir := t.TempDir()
	root, socks := filepath.Join(dir, "root"), filepath.Join(dir, "socks")
	calls := filepath.Join(dir, "calls")
	docker := filepath.Join(dir, "docker")
	require.NoError(t, os.WriteFile(docker, []byte("#!/bin/sh\necho \"$*\" >> "+calls+"\ncase \"$1\" in inspect) echo false;; esac\n"), 0o700)) //nolint:gosec // test script
	sandbox := filepath.Join(root, "inst-a")
	require.NoError(t, os.MkdirAll(filepath.Join(sandbox, "snapshot"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(sandbox, "disk.ext4"), nil, 0o600))
	d := firecracker.New(firecracker.Config{
		Root: root, Sockets: socks, Docker: docker, RootfsDir: "/img/default",
		Images:   map[string]string{"default": "/img/default", "big": "/img/big"},
		FreeDisk: func(string) (uint64, uint64, error) { return 1 << 40, 1 << 41, nil },
	})
	ctx := context.Background()

	_, err := d.Create(ctx, core.SandboxSpec{ID: "inst-b", Image: "nope"})
	require.ErrorContains(t, err, `"nope"`)

	// no recorded file: default
	sb, err := d.Attach(ctx, core.SandboxSpec{ID: "inst-a", Gateways: []string{"g"}})
	require.NoError(t, err)
	sw, ok := sb.(core.ImageSwitcher)
	require.True(t, ok)
	require.Equal(t, "default", sw.Image())

	require.ErrorContains(t, sw.SwitchImage(ctx, "nope"), `"nope"`)
	require.NoError(t, sw.SwitchImage(ctx, "big"))
	require.Equal(t, "big", sw.Image())
	require.NoDirExists(t, filepath.Join(sandbox, "snapshot"))
	b, err := os.ReadFile(filepath.Join(sandbox, "image"))
	require.NoError(t, err)
	require.Equal(t, "big", strings.TrimSpace(string(b)))
	cfg, err := os.ReadFile(filepath.Join(sandbox, "config.json"))
	require.NoError(t, err)
	require.Contains(t, string(cfg), "orc.image=big")
	require.NoError(t, sb.Destroy(ctx))

	// attach after a restart uses the recorded image
	require.NoError(t, os.MkdirAll(sandbox, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(sandbox, "disk.ext4"), nil, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(sandbox, "image"), []byte("big\n"), 0o600))
	sb, err = d.Attach(ctx, core.SandboxSpec{ID: "inst-a"})
	require.NoError(t, err)
	require.Equal(t, "big", sb.(core.ImageSwitcher).Image())
}
