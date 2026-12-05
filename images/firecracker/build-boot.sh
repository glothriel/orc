#!/bin/bash
# Builds the sandbox-boot artifact: the kernel (Firecracker's CI kernel, KERNEL_URL)
# and the initrd (a newc cpio of the boot image with a static orc-sandboxd).
# Pushes it with oras or places it in the local cache as local:NAME.
#
# Usage: build-boot.sh [--push REF | --local NAME] [--cache DIR]
# Needs docker and go; for --push, oras with credentials in the docker config.
set -euo pipefail
cd "$(dirname "$0")"
. ./lib.sh
parse_args "$@"
((${#POSITIONAL[@]} == 0)) || die "usage: build-boot.sh [--push REF | --local NAME] [--cache DIR]"
KERNEL_URL=${KERNEL_URL:-https://s3.amazonaws.com/spec.ccfc.min/firecracker-ci/v1.15/x86_64/vmlinux-6.1.155}

work=$(mktemp -d)
cid=
trap 'rm -rf "$work"; [[ -z $cid ]] || docker rm -f "$cid" >/dev/null' EXIT

mkdir "$work/ctx"
cp boot/Dockerfile boot/init boot/stage2 "$work/ctx/"
(cd ../.. && CGO_ENABLED=0 go build -trimpath -o "$work/ctx/orc-sandboxd" ./cmd/orc-sandboxd)
tag=orc-sandboxd-init-build:$$
docker build -q -t "$tag" "$work/ctx" >/dev/null
cid=$(docker create "$tag" /init)

# newc cpio of the image's filesystem, made by busybox in a container so
# the owners stay root.
docker export "$cid" | docker run --rm -i alpine:3.22 sh -c '
  set -e; mkdir /r; tar -C /r -x; rm -f /r/.dockerenv; cd /r
  find . | cpio -o -H newc 2>/dev/null' > "$work/initrd.cpio"

# The kernel is downloaded once per URL.
mkdir -p "$CACHE/downloads"
kfile=$CACHE/downloads/$(sha256sum <<<"$KERNEL_URL" | cut -c1-16)-$(basename "$KERNEL_URL")
[[ -f $kfile ]] || { curl -fL "$KERNEL_URL" -o "$kfile.tmp.$$" && mv "$kfile.tmp.$$" "$kfile"; }
cp "$kfile" "$work/vmlinux"

if [[ -n $PUSH ]]; then
  (cd "$work" && push_artifact "$PUSH" "$BOOT_TYPE" "vmlinux:$KERNEL_TYPE" "initrd.cpio:$INITRD_TYPE")
else
  # The local digest covers both files.
  hex=$(cat "$work/vmlinux" "$work/initrd.cpio" | sha256sum | cut -d' ' -f1)
  d=$(cache_dir "$CACHE" "$hex")
  cache_put "$work/vmlinux" "$d/vmlinux"
  cache_put "$work/initrd.cpio" "$d/initrd.cpio"
  cache_local "$CACHE" "$LOCAL" "$hex"
  echo "local:$LOCAL = sha256:$hex in $CACHE"
fi
