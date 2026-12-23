package firecracker

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"time"

	"orc/internal/core"
)

// dockerCachePath is the path whose cache holds Docker's default store.
const dockerCachePath = "/var/lib/docker"

// dockerCleanTimeout bounds the whole cleanup of a Docker cache.
const dockerCleanTimeout = 5 * time.Minute

// dockerCleanSteps run in order in the guest as root while dockerd is up. A
// failing step fails the cleanup, which discards the disk.
func dockerCleanSteps() []struct{ name, script string } {
	return []struct{ name, script string }{
		{"remove containers", `ids=$(docker ps -aq); [ -z "$ids" ] || docker rm -f $ids`},
		{"prune networks", `docker network prune -f`},
		{"prune volumes", `docker volume prune -a -f`},
		{"prune dangling images", `docker image prune -f`},
	}
}

// dockerStopScript stops dockerd and waits until it is gone.
const dockerStopScript = `if pgrep -x dockerd >/dev/null; then
  pkill -TERM -x dockerd
  i=0
  while pgrep -x dockerd >/dev/null; do
    i=$((i + 1)); [ "$i" -le 600 ] || { echo "dockerd did not stop" >&2; exit 1; }
    sleep 0.1
  done
fi`

// dockerSweepScript removes the per-workload state of Docker's default store
// on the disk mounted at $1 (dockerd is stopped): the contents of containers/
// and volumes/, the network database and the containerd runtime tasks. Layers
// (content, snapshots, metadata, image/) and BuildKit's cache stay.
const dockerSweepScript = `set -eu
root=$1
[ -d "$root" ] || { echo "$root is not a directory" >&2; exit 1; }
for d in containers volumes; do
  [ -d "$root/$d" ] && find "$root/$d" -mindepth 1 -delete
done
rm -f "$root/network/files/local-kv.db"
for d in "$root"/containerd/daemon/io.containerd.runtime.*.task "$root"/containerd/daemon/io.containerd.runtime.v1.linux; do
  [ -d "$d" ] && find "$d" -mindepth 1 -delete
done
rm -rf "$root/tmp"
exit 0`

// dockerCleanup is the CacheCleanup of a driver: for a cache at
// /var/lib/docker it removes everything of a workload but the layers, tagged
// images and BuildKit cache. Other caches need nothing.
func dockerCleanup(ctx context.Context, sb core.Sandbox, caches []core.CacheMount) error {
	var docker *core.CacheMount
	for i := range caches {
		if caches[i].Path == dockerCachePath {
			docker = &caches[i]
		}
	}
	if docker == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dockerCleanTimeout)
	defer cancel()
	for _, step := range dockerCleanSteps() {
		if _, err := guestRoot(ctx, sb, step.script); err != nil {
			return fmt.Errorf("docker cache: %s: %w", step.name, err)
		}
	}
	left, err := guestRoot(ctx, sb, `docker ps -aq`)
	if err != nil {
		return fmt.Errorf("docker cache: list containers: %w", err)
	}
	if strings.TrimSpace(left) != "" {
		return fmt.Errorf("docker cache: containers left after removal: %s", strings.Join(strings.Fields(left), " "))
	}
	if _, err := guestRoot(ctx, sb, dockerStopScript); err != nil {
		return fmt.Errorf("docker cache: stop dockerd: %w", err)
	}
	if _, err := guestRoot(ctx, sb, dockerSweepScript, "/cache/"+docker.Name); err != nil {
		return fmt.Errorf("docker cache: sweep: %w", err)
	}
	return nil
}

// guestRoot runs a script with sh as root in the guest and returns its
// output; a nonzero exit is an error with the standard error output.
func guestRoot(ctx context.Context, sb core.Sandbox, script string, args ...string) (string, error) {
	argv := append([]string{"sudo", "-n", "sh", "-c", script, "sh"}, args...)
	var out, errOut bytes.Buffer
	code, err := sb.Exec(ctx, core.SandboxExec{Args: argv, Stdout: &out, Stderr: &errOut})
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("exit code %d: %s", code, strings.TrimSpace(errOut.String()))
	}
	return out.String(), nil
}
