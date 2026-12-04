package main

import (
	"bytes"
	"context"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/sandbox/host"
)

func TestSandboxDriverConfig(t *testing.T) {
	d, err := sandboxDriver(context.Background(), edgeConfig{Root: "/r"}, slog.Default())
	require.NoError(t, err)
	require.Equal(t, host.Driver{Root: "/r/sandboxes"}, d)
	_, err = sandboxDriver(context.Background(), edgeConfig{Sandbox: sandboxConfig{Driver: "chroot"}}, slog.Default())
	require.ErrorContains(t, err, `sandbox.driver: "chroot" is not host or firecracker`)
}

func TestFirecrackerDefaults(t *testing.T) {
	r := firecrackerConfig{}.withDefaults("1.2.3")
	require.Equal(t, "ghcr.io/glothriel/orc/sandbox-rootfs:1.2.3", r.Rootfs)
	require.Equal(t, "ghcr.io/glothriel/orc/sandbox-boot:1.2.3", r.Boot)
	require.Equal(t, "ghcr.io/glothriel/orc/sandbox-runner:1.2.3", r.Runner)
	require.Contains(t, r.Cache, ".orc/artifacts")
	d := firecrackerConfig{Runner: "mine"}.withDefaults("dev")
	require.Equal(t, "local:sandbox-rootfs", d.Rootfs)
	require.Equal(t, "local:sandbox-boot", d.Boot)
	require.Equal(t, "mine", d.Runner)
}

func TestHostDriverWarnsOnImageKeys(t *testing.T) {
	var buf bytes.Buffer
	l := slog.New(slog.NewTextHandler(&buf, nil))
	cfg := edgeConfig{Sandbox: sandboxConfig{Firecracker: firecrackerConfig{Rootfs: "x"}}}
	_, err := sandboxDriver(context.Background(), cfg, l)
	require.NoError(t, err)
	require.Contains(t, buf.String(), "ignored by the host driver")
	buf.Reset()
	_, err = sandboxDriver(context.Background(), edgeConfig{}, l)
	require.NoError(t, err)
	require.Empty(t, buf.String())
}
