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
	require.Equal(t, "ghcr.io/glothriel/orc/guest:1.2.3", r.GuestImage)
	require.Equal(t, "ghcr.io/glothriel/orc/guest-init:1.2.3", r.InitImage)
	require.Equal(t, "ghcr.io/glothriel/orc/fc-runner:1.2.3", r.Image)
	require.Contains(t, r.Cache, ".orc/artifacts")
	d := firecrackerConfig{Image: "mine"}.withDefaults("dev")
	require.Equal(t, "local:guest", d.GuestImage)
	require.Equal(t, "local:guest-init", d.InitImage)
	require.Equal(t, "mine", d.Image)
}

func TestHostDriverWarnsOnImageKeys(t *testing.T) {
	var buf bytes.Buffer
	l := slog.New(slog.NewTextHandler(&buf, nil))
	cfg := edgeConfig{Sandbox: sandboxConfig{Firecracker: firecrackerConfig{GuestImage: "x"}}}
	_, err := sandboxDriver(context.Background(), cfg, l)
	require.NoError(t, err)
	require.Contains(t, buf.String(), "ignored by the host driver")
	buf.Reset()
	_, err = sandboxDriver(context.Background(), edgeConfig{}, l)
	require.NoError(t, err)
	require.Empty(t, buf.String())
}
