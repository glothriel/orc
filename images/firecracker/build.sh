#!/bin/bash
# Builds what the firecracker sandbox driver needs into ASSETS (default
# ~/.orc/firecracker): the runner image (orc-fc-runner), the guest's root
# filesystem rootfs.ext4 with orc-guest, and, when missing, the
# Firecracker binary and the guest kernel (Firecracker's CI kernel 6.1).
# Needs docker and go; no root.
set -euo pipefail
cd "$(dirname "$0")"
ASSETS=${1:-$HOME/.orc/firecracker}
ROOTFS_SIZE=${ROOTFS_SIZE:-6G}
FC_VERSION=${FC_VERSION:-v1.18.0}
KERNEL_URL=${KERNEL_URL:-https://s3.amazonaws.com/spec.ccfc.min/firecracker-ci/v1.15/x86_64/vmlinux-6.1.155}
mkdir -p "$ASSETS"

if [[ ! -x $ASSETS/firecracker ]]; then
  curl -fL "https://github.com/firecracker-microvm/firecracker/releases/download/$FC_VERSION/firecracker-$FC_VERSION-x86_64.tgz" \
    | tar xz -O "release-$FC_VERSION-x86_64/firecracker-$FC_VERSION-x86_64" > "$ASSETS/firecracker"
  chmod +x "$ASSETS/firecracker"
fi
[[ -f $ASSETS/vmlinux ]] || curl -fLo "$ASSETS/vmlinux" "$KERNEL_URL"

docker build -q -t orc-fc-runner runner/

ctx=$(mktemp -d)
trap 'rm -rf "$ctx"' EXIT
cp guest/Dockerfile guest/orc-init "$ctx/"
(cd ../.. && CGO_ENABLED=0 go build -trimpath -o "$ctx/orc-guest" ./cmd/orc-guest)
docker build -q -t orc-fc-guest "$ctx"

# ext4 from the image's filesystem, in a container so files keep root
# ownership without sudo on the host.
cid=$(docker create orc-fc-guest)
trap 'rm -rf "$ctx"; docker rm -f "$cid" >/dev/null' EXIT
rm -f "$ASSETS/rootfs.ext4"
docker export "$cid" | docker run --rm -i -v "$ASSETS:/out" --entrypoint bash orc-fc-runner -c "
  set -e; mkdir /r; tar -C /r -x; rm -f /r/.dockerenv
  mkfs.ext4 -q -F -L rootfs -d /r /out/rootfs.ext4 $ROOTFS_SIZE
  chown $(id -u):$(id -g) /out/rootfs.ext4"
ls -lsh "$ASSETS"
