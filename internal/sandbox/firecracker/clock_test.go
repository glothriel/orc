//go:build linux

package firecracker_test

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/sandbox/firecracker"
)

// TestWakeRefreshesClock: a cold wake (no snapshot) boots with orc.now of
// the wake, not of the config written before (the VM would come up with
// the clock of its creation).
func TestWakeRefreshesClock(t *testing.T) {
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
elif [ "$1" = inspect ]; then
  echo false
fi
`
	require.NoError(t, os.WriteFile(docker, []byte(script), 0o700)) //nolint:gosec // test script
	root := filepath.Join(dir, "root")
	sandbox := filepath.Join(root, "inst-a")
	require.NoError(t, os.MkdirAll(sandbox, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(sandbox, "disk.ext4"), nil, 0o600))
	d := firecracker.New(firecracker.Config{
		RootfsDir: filepath.Join(dir, "sandbox"), BootDir: filepath.Join(dir, "init"), Root: root, Sockets: filepath.Join(dir, "socks"),
		Docker: docker, BootTimeout: 100 * time.Millisecond,
		FreeDisk: func(string) (uint64, uint64, error) { return 1 << 40, 1 << 41, nil },
	})
	ctx := context.Background()
	sb, err := d.Attach(ctx, core.SandboxSpec{ID: "inst-a"})
	require.NoError(t, err)

	// the config of an earlier boot
	cfgPath := filepath.Join(sandbox, "config.json")
	b, err := os.ReadFile(cfgPath)
	require.NoError(t, err)
	now := regexp.MustCompile(`orc\.now=\d+`)
	require.NoError(t, os.WriteFile(cfgPath, now.ReplaceAll(b, []byte("orc.now=5")), 0o600))

	before := time.Now().Unix()
	sl, ok := sb.(core.Sleeper)
	require.True(t, ok)
	require.Error(t, sl.Wake(ctx)) // no sandbox answers
	booted, err := os.ReadFile(filepath.Join(out, "config.json"))
	require.NoError(t, err)
	m := regexp.MustCompile(`orc\.now=(\d+)`).FindSubmatch(booted)
	require.NotNil(t, m)
	at, err := strconv.ParseInt(string(m[1]), 10, 64)
	require.NoError(t, err)
	require.GreaterOrEqual(t, at, before)
}
