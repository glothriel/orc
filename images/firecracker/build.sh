#!/bin/bash
# DEV ONLY. Builds what a `dev` orc binary uses into CACHE (default
# ~/.orc/artifacts): the runner image orc-sandbox-runner, the sandbox image,
# and the artifacts local:sandbox-rootfs and local:sandbox-boot. Releases publish the
# same things to a registry (see .github/workflows/release.yml).
# Needs docker and go; no root.
set -euo pipefail
cd "$(dirname "$0")"
. ./lib.sh
CACHE=${1:-$DEFAULT_CACHE}

# The runner image first: both scripts use it (mkfs, resize2fs, zstd).
docker build -q -t "$RUNNER_IMAGE" runner/
docker build -q -t orc-sandbox sandbox/

./build-rootfs.sh --local sandbox-rootfs --cache "$CACHE" sandbox/
./build-boot.sh --local sandbox-boot --cache "$CACHE"
ls -lsh "$CACHE/local"
