//go:build integration && linux

package firecracker_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

// dockerMarker is a recognizable credential and build secret.
const dockerMarker = "orc-secret-marker-7f3a9"

// TestDockerCache: a cache at /var/lib/docker keeps layers and BuildKit
// cache and nothing else of a workload. A sandbox builds an image, runs a
// container with a volume and a network and releases; the next sandbox on the
// disk lists none of them, has the image and builds it again from the cache.
// The Docker layout under the disk is logged.
// go test -tags integration -run TestDockerCache -v ./internal/sandbox/firecracker/
func TestDockerCache(t *testing.T) {
	v := newCacheVM(t)
	dock := core.CacheMount{Name: "docker", Path: "/var/lib/docker"}
	sb := v.create("docker-a", dock)
	out := v.run(sb, `set -e
awk '$5 == "/var/lib/docker" { print "bound", $3 }' /proc/self/mountinfo
awk '$5 == "/data" { print "data", $3 }' /proc/self/mountinfo
sudo ls /data/docker 2>&1 | head -1 || true
mkdir -p /tmp/b && cd /tmp/b
printf 'FROM busybox\nRUN echo layer > /layer\nRUN --mount=type=secret,id=tok test -s /run/secrets/tok\n' > Dockerfile
mkdir -p ~/.docker
echo '{"auths":{"registry.example":{"auth":"'$(printf %s `+dockerMarker+` | base64 -w0)'"}}}' > ~/.docker/config.json
printf %s `+dockerMarker+` > /tmp/tok
DOCKER_BUILDKIT=1 docker build -q --secret id=tok,src=/tmp/tok -t cached:v1 . >/dev/null
docker network create wl-net >/dev/null
docker volume create wl-vol >/dev/null
docker run -d --name wl-c --network wl-net -v wl-vol:/v busybox sleep 1000 >/dev/null
docker ps -aq | wc -l`)
	t.Log(out)
	require.Contains(t, out, "bound 254:32")
	require.NoError(t, sb.(core.CacheReleaser).ReleaseCaches(v.ctx, true))
	require.NoError(t, sb.Destroy(v.ctx))
	idle := 0
	for _, n := range v.pool() {
		if strings.HasSuffix(n, ".idle") {
			idle++
		}
	}
	require.Equal(t, 1, idle, "the docker disk is returned: %v", v.pool())

	sb2 := v.create("docker-b", dock)
	out = v.run(sb2, `set -e
echo "containers: $(docker ps -aq | wc -l)"
echo "networks: $(docker network ls --format '{{.Name}}' | sort | tr '\n' ' ')"
echo "volumes: $(docker volume ls -q | wc -l)"
echo "images: $(docker images --format '{{.Repository}}:{{.Tag}}' | sort | tr '\n' ' ')"
echo "--- layout"
sudo find /var/lib/docker -maxdepth 3 -not -path '*/overlay2/*' -not -path '*/blobs/*' | sort | head -80
echo "--- build"
mkdir -p /tmp/b && cd /tmp/b
printf 'FROM busybox\nRUN echo layer > /layer\nRUN --mount=type=secret,id=tok test -s /run/secrets/tok\n' > Dockerfile
printf %s `+dockerMarker+` > /tmp/tok
DOCKER_BUILDKIT=1 docker build --progress=plain --secret id=tok,src=/tmp/tok -t cached:v2 . 2>&1 | tail -20
echo "--- credentials"
set -o pipefail 2>/dev/null || true
scan() { sudo find /var/lib/docker -type f -exec grep -l -e `+dockerMarker+` -e "$(printf %s `+dockerMarker+` | base64 -w0)" {} + | wc -l; }
echo "marker files: $(scan)"
sudo sh -c 'echo `+dockerMarker+` > /var/lib/docker/probe'
echo "probe finds: $(scan)"
sudo rm /var/lib/docker/probe
echo "config.json files: $(sudo find /var/lib/docker -name config.json | wc -l)"`)
	t.Log(out)
	for _, want := range []string{"containers: 0\n", "volumes: 0\n", "cached:v1", "CACHED"} {
		require.Contains(t, out, want)
	}
	require.Contains(t, out, "marker files: 0\n", "no credential or build secret of the earlier workload is on the disk")
	require.Contains(t, out, "probe finds: 1\n", "the scan finds a marker")
	require.Contains(t, out, "config.json files: 0\n")
	require.NotContains(t, out, "wl-net")
	require.NotContains(t, out, "wl-vol")
	require.Contains(t, out, "networks: bridge host none \n")
	require.NoError(t, sb2.(core.CacheReleaser).ReleaseCaches(v.ctx, true))
}
