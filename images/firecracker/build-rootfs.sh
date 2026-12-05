#!/bin/bash
# Turns a Dockerfile into a sandbox-rootfs artifact: builds CONTEXT with docker,
# makes an ext4 of the image's filesystem in the runner image (no root),
# shrinks it with resize2fs -M and either pushes it with oras or places it
# in the local cache as local:NAME.
#
# Usage: build-rootfs.sh [--push REF | --local NAME] [--cache DIR] CONTEXT
# Needs docker, the runner image (RUNNER_IMAGE, default orc-sandbox-runner) and,
# for --push, oras with credentials in the docker config.
set -euo pipefail
cd "$(dirname "$0")"
. ./lib.sh
parse_args "$@"
((${#POSITIONAL[@]} == 1)) || die "usage: build-rootfs.sh [--push REF | --local NAME] [--cache DIR] CONTEXT"
context=$(cd "${POSITIONAL[0]}" && pwd)

work=$(mktemp -d)
cid=
trap 'rm -rf "$work"; [[ -z $cid ]] || docker rm -f "$cid" >/dev/null' EXIT
tag=orc-sandboxd-build:$$
docker build -q -t "$tag" "$context" >/dev/null
cid=$(docker create "$tag")

# The ext4 is made in a container so files keep root ownership without
# sudo. mkfs gets room for the files, resize2fs -M cuts it to the minimum.
compress=0
[[ -z $PUSH ]] || compress=1
docker export "$cid" | docker run --rm -i -v "$work:/out" --entrypoint bash "$RUNNER_IMAGE" -c "
  set -euo pipefail
  mkdir /r; tar -C /r -x; rm -f /r/.dockerenv
  kb=\$(du -sk /r | cut -f1)
  mkfs.ext4 -q -F -L rootfs -d /r /out/rootfs.ext4 \$((kb + kb / 4 + 65536))k
  e2fsck -fy /out/rootfs.ext4 >/dev/null || [ \$? -lt 4 ]
  resize2fs -M /out/rootfs.ext4 >/dev/null
  if [ $compress = 1 ]; then zstd -3 -q -T0 /out/rootfs.ext4 -o /out/rootfs.ext4.zst; fi
  chmod -R a+rw /out"  # not chown: rootless docker maps uids

if [[ -n $PUSH ]]; then
  (cd "$work" && push_artifact "$PUSH" "$ROOTFS_TYPE" "rootfs.ext4.zst:$ROOTFS_TYPE")
else
  hex=$(sha256_of "$work/rootfs.ext4")
  cache_put "$work/rootfs.ext4" "$(cache_dir "$CACHE" "$hex")/rootfs.ext4"
  cache_local "$CACHE" "$LOCAL" "$hex"
  echo "local:$LOCAL = sha256:$hex in $CACHE"
fi
