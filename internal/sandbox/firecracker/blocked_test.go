//go:build linux

package firecracker_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/sandbox/firecracker"
)

// TestRunnerGetsBlockedCIDRs: the runner container is started with the
// blocked CIDRs in ORC_BLOCKED_CIDRS.
func TestRunnerGetsBlockedCIDRs(t *testing.T) {
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	docker := filepath.Join(dir, "docker")
	script := "#!/bin/sh\nif [ \"$1\" = inspect ]; then echo false; else echo \"$*\" >> " + calls + "; fi\n"
	require.NoError(t, os.WriteFile(docker, []byte(script), 0o700)) //nolint:gosec // test script
	root := filepath.Join(dir, "root")
	require.NoError(t, os.MkdirAll(filepath.Join(root, "inst-a"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(root, "inst-a", "disk.ext4"), nil, 0o600))
	d := firecracker.New(firecracker.Config{
		RootfsDir: filepath.Join(dir, "sandbox"), BootDir: filepath.Join(dir, "init"), Root: root, Sockets: filepath.Join(dir, "socks"),
		Docker: docker, BootTimeout: 100 * time.Millisecond, BlockedCIDRs: []string{"10.0.0.0/8", "fc00::/7"},
		FreeDisk: func(string) (uint64, uint64, error) { return 1 << 40, 1 << 41, nil },
	})
	sb, err := d.Attach(context.Background(), core.SandboxSpec{ID: "inst-a"})
	require.NoError(t, err)
	require.Error(t, sb.(core.Sleeper).Wake(context.Background()))
	b, err := os.ReadFile(calls)
	require.NoError(t, err)
	require.Contains(t, string(b), "-e ORC_BLOCKED_CIDRS=10.0.0.0/8,fc00::/7 ")
}

// TestRunnerBlockRules runs the blocking part of run.sh with a fake iptables:
// IPv4 entries are inserted at the top of FORWARD, IPv6 ones skipped, and a
// failing rule does not abort the script.
func TestRunnerBlockRules(t *testing.T) {
	src, err := os.ReadFile("../../../images/firecracker/runner/run.sh")
	require.NoError(t, err)
	text := string(src)
	start := strings.Index(text, "IFS=',' read -ra blocked")
	end := strings.Index(text, "iptables -t nat")
	require.Greater(t, start, 0)
	require.Greater(t, end, start)
	require.Less(t, end, strings.Index(text, "-i tap0 -o eth0 -j ACCEPT"), "rules come before the ACCEPT")

	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	bin := filepath.Join(dir, "bin")
	require.NoError(t, os.MkdirAll(bin, 0o700))
	fake := "#!/bin/sh\necho \"$*\" >> " + log + "\ncase \"$*\" in *192.168*) exit 1;; esac\n"
	require.NoError(t, os.WriteFile(filepath.Join(bin, "iptables"), []byte(fake), 0o700)) //nolint:gosec // test script
	body := "set -euo pipefail\n" + text[start:end] + "echo done\n"
	cmd := exec.Command("bash", "-c", body)
	cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "ORC_BLOCKED_CIDRS=10.0.0.0/8,fc00::/7,192.168.0.0/16,169.254.0.0/16"}
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	require.Contains(t, string(out), "done")
	got, err := os.ReadFile(log)
	require.NoError(t, err)
	require.Equal(t, "-I FORWARD 1 -i tap0 -d 10.0.0.0/8 -j DROP\n-I FORWARD 1 -i tap0 -d 192.168.0.0/16 -j DROP\n-I FORWARD 1 -i tap0 -d 169.254.0.0/16 -j DROP\n", string(got))
}
