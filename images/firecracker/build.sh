#!/bin/bash
# DEV ONLY. Builds what a `dev` orc binary uses into CACHE (default
# ~/.orc/artifacts): the runner image orc-fc-runner, the guest-base image,
# and the artifacts local:guest and local:guest-init. Releases publish the
# same things to a registry (see .github/workflows/release.yml).
# Needs docker and go; no root.
set -euo pipefail
cd "$(dirname "$0")"
. ./lib.sh
CACHE=${1:-$DEFAULT_CACHE}

# The runner image first: both scripts use it (mkfs, resize2fs, zstd).
docker build -q -t "$RUNNER_IMAGE" runner/
docker build -q -t orc-fc-guest-base guest/

./build-guest.sh --local guest --cache "$CACHE" guest/
./build-init.sh --local guest-init --cache "$CACHE"
ls -lsh "$CACHE/local"
