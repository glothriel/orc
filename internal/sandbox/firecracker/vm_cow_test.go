//go:build firecracker

package firecracker_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/sandbox/firecracker"
)

func sha(t *testing.T, path string) string {
	t.Helper()
	f, err := os.Open(path)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	h := sha256.New()
	_, err = io.Copy(h, f)
	require.NoError(t, err)
	return string(h.Sum(nil))
}

func run(t *testing.T, ctx context.Context, sb core.Sandbox, script string) string {
	t.Helper()
	var out bytes.Buffer
	code, err := sb.Exec(ctx, core.SandboxExec{Args: []string{"bash", "-c", "set -e; " + script}, Stdout: &out, Stderr: &out})
	require.NoError(t, err, out.String())
	require.Equal(t, 0, code, out.String())
	return out.String()
}

// TestCopyOnWrite boots two VMs from one sandbox dir: a write in one is
// invisible in the other, the template is untouched, docker works in both,
// and the create time and real disk bytes per sandbox are logged.
// go test -tags firecracker -run TestCopyOnWrite ./internal/sandbox/firecracker/
func TestCopyOnWrite(t *testing.T) {
	rootfs, boot := os.Getenv("ORC_FC_ROOTFS"), os.Getenv("ORC_FC_BOOT")
	if rootfs == "" || boot == "" {
		t.Skip("ORC_FC_ROOTFS and ORC_FC_BOOT (artifact directories) are not set")
	}
	tpl := filepath.Join(rootfs, "rootfs.ext4")
	fi, err := os.Stat(tpl)
	require.NoError(t, err)
	sum, mtime := sha(t, tpl), fi.ModTime()

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	root := t.TempDir()
	d := firecracker.New(firecracker.Config{RootfsDir: rootfs, BootDir: boot, Runner: "orc-sandbox-runner", Root: root})
	var sbs []core.Sandbox
	for _, id := range []string{"cowa", "cowb"} {
		start := time.Now()
		sb, err := d.Create(ctx, core.SandboxSpec{ID: id})
		require.NoError(t, err)
		t.Logf("%s: create took %s", id, time.Since(start))
		defer func() { require.NoError(t, sb.Destroy(context.Background())) }()
		sbs = append(sbs, sb)
	}
	a, b := sbs[0], sbs[1]

	// writes on the overlay root and in the work dir stay in their VM
	run(t, ctx, a, "echo from-a | sudo -n tee /etc/cow-marker >/dev/null; echo from-a > /home/orc/cow-marker")
	require.Equal(t, "from-a", strings.TrimSpace(run(t, ctx, a, "cat /etc/cow-marker /home/orc/cow-marker | sort -u")))
	require.Equal(t, "none", strings.TrimSpace(run(t, ctx, b, "ls /etc/cow-marker /home/orc/cow-marker >/dev/null 2>&1 && echo found || echo none")))

	// docker works in both sandboxes
	for _, sb := range sbs {
		require.Contains(t, run(t, ctx, sb, "docker info --format '{{.ServerVersion}}' >/dev/null && echo docker-ok"), "docker-ok")
	}

	for _, id := range []string{"cowa", "cowb"} {
		var st syscall.Stat_t
		require.NoError(t, syscall.Stat(filepath.Join(root, id, "disk.ext4"), &st))
		t.Logf("%s: disk apparent %d MiB, allocated %d MiB", id, st.Size>>20, st.Blocks*512>>20)
	}

	// the template is unchanged
	fi2, err := os.Stat(tpl)
	require.NoError(t, err)
	require.Equal(t, sum, sha(t, tpl), "template content changed")
	require.True(t, mtime.Equal(fi2.ModTime()), "template mtime changed")
}
