#!/bin/bash
# Runs the tests that boot real Firecracker VMs, which CI skips. Builds the
# runner image and the artifacts first (cached), like build.sh.
# Usage: test-vm.sh [go test arguments], for example -run TestVMHibernate
# Needs /dev/kvm, docker, go and some GB of disk; no root.
set -euo pipefail
cd "$(dirname "$0")"
. ./lib.sh
[[ -r /dev/kvm && -w /dev/kvm ]] || die "no read-write access to /dev/kvm: $(ls -l /dev/kvm 2>&1)"
docker info >/dev/null || die "docker does not answer"

# One run per user: a worker that starts removes every sandbox in the shared
# sockets directory, also those of another test. -p 1 is for the same reason.
work=${XDG_CACHE_HOME:-$HOME/.cache}/orc-test-vm
mkdir -p "$work"
exec 9>"$work/lock"
flock 9

./build.sh
blob() { echo "$DEFAULT_CACHE/blobs/$(sed 's/:/-/' "$DEFAULT_CACHE/local/$1")"; }
ORC_FC_ROOTFS=$(blob sandbox-rootfs)
ORC_FC_BOOT=$(blob sandbox-boot)
export ORC_FC_ROOTFS ORC_FC_BOOT TMPDIR=$work # /tmp may be in memory
cd ../..
go test -p 1 -count 1 -timeout 30m -v -tags 'integration firecracker' \
  -run '^(TestFirecracker|TestVM|TestCopyOnWrite)' "$@" ./cmd/orc ./internal/sandbox/firecracker
