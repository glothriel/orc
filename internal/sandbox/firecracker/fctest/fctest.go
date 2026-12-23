//go:build linux

// Package fctest is the helper of the tests that boot real Firecracker
// microVMs (the `integration` build tag).
package fctest

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// Artifacts are the directories of the sandbox artifacts built by
// images/firecracker/build.sh.
type Artifacts struct {
	// Rootfs holds rootfs.ext4 (ORC_FC_ROOTFS).
	Rootfs string
	// Boot holds vmlinux and initrd.cpio (ORC_FC_BOOT).
	Boot string
}

// Runner is the runner image built by images/firecracker/build.sh.
const Runner = "orc-sandbox-runner"

// Setup skips the test without /dev/kvm or without ORC_FC_ROOTFS and
// ORC_FC_BOOT. Otherwise it takes the user's lock for the test's duration,
// because a starting worker's Recover removes every sandbox of the shared
// sockets directory: VM tests of one user run one at a time.
func Setup(t *testing.T) Artifacts {
	t.Helper()
	a := Artifacts{Rootfs: os.Getenv("ORC_FC_ROOTFS"), Boot: os.Getenv("ORC_FC_BOOT")}
	if a.Rootfs == "" || a.Boot == "" {
		t.Skip("ORC_FC_ROOTFS and ORC_FC_BOOT (artifact directories of images/firecracker/build.sh) are not set")
	}
	if _, err := os.Stat("/dev/kvm"); err != nil {
		t.Skipf("no /dev/kvm: %v", err)
	}
	lock := filepath.Join(os.TempDir(), fmt.Sprintf("orc-fc-test-%d.lock", os.Getuid()))
	f, err := os.OpenFile(lock, os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // the user's own lock file
	if err != nil {
		t.Fatalf("fctest: lock: %v", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil { //nolint:gosec // a file descriptor
		_ = f.Close()
		t.Fatalf("fctest: lock: %v", err)
	}
	t.Cleanup(func() { _ = f.Close() }) // closing releases the lock
	return a
}

// ShortDir makes a temporary directory with a path short enough for the unix
// sockets of a sandbox (t.TempDir's can be too long), removed at the end.
func ShortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "orcfc")
	if err != nil {
		t.Fatalf("fctest: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}
