#!/bin/bash
# Runs the microVM of /vm/config.json; the VM's serial console is this
# container's output. Firecracker runs as root here, so its vsock socket
# is opened to the worker's user (the sandbox directory itself is private).
set -euo pipefail

ip tuntap add tap0 mode tap
ip addr add 172.16.0.1/30 dev tap0
ip link set tap0 up
# sandbox.blocked_cidrs: IPv4 entries are dropped before any ACCEPT of the tap;
# the VM has no IPv6 route, so IPv6 entries are skipped. A failing rule never
# aborts the runner under set -e.
IFS=',' read -ra blocked <<< "${ORC_BLOCKED_CIDRS:-}"
for cidr in "${blocked[@]}"; do
  [[ -z "$cidr" || "$cidr" == *:* ]] && continue
  iptables -I FORWARD 1 -i tap0 -d "$cidr" -j DROP || echo "runner: cannot block $cidr" >&2
done
iptables -t nat -A POSTROUTING -s 172.16.0.0/30 -o eth0 -j MASQUERADE
iptables -A FORWARD -i tap0 -o eth0 -j ACCEPT
iptables -A FORWARD -i eth0 -o tap0 -m conntrack --ctstate RELATED,ESTABLISHED -j ACCEPT

# vdb, the sandbox's writable disk, is formatted here before the VM starts, only
# when it holds no ext4 filesystem: a woken sandbox keeps its files
if [[ "$(blkid -p -o value -s TYPE /vm/disk.ext4 || true)" != ext4 ]]; then
  mkfs.ext4 -F -q -E lazy_itable_init=1,nodiscard /vm/disk.ext4
fi

# the cache disks (/disks/<name>.ext4, one volume each) likewise; the root of a
# new one holds only the build's files, so the lost+found of mkfs is removed
for disk in /disks/*.ext4; do
  [[ -e "$disk" ]] || continue
  if [[ "$(blkid -p -o value -s TYPE "$disk" || true)" != ext4 ]]; then
    mkfs.ext4 -F -q -m 0 -E lazy_itable_init=1,nodiscard "$disk"
    debugfs -w -R "rmdir lost+found" "$disk"
  fi
done

rm -f /sock/v.sock /vm/api.sock
if [[ -f /vm/snapshot/state && -f /vm/snapshot/mem ]]; then
  # a hibernated sandbox: load its memory snapshot, which resumes the VM
  # with its processes (the files are deleted by the worker after the wake)
  firecracker --api-sock /vm/api.sock --level Warning &
  pid=$!
  for _ in $(seq 500); do [[ -S /vm/api.sock ]] && break; sleep 0.01; done
  if ! curl -sS --fail-with-body --unix-socket /vm/api.sock -X PUT http://localhost/snapshot/load \
    -H 'Content-Type: application/json' \
    -d '{"snapshot_path":"/vm/snapshot/state","mem_backend":{"backend_path":"/vm/snapshot/mem","backend_type":"File"},"resume_vm":true}'; then
    kill $pid || true
    exit 1
  fi
else
  # the API socket is for the snapshot script
  firecracker --api-sock /vm/api.sock --config-file /vm/config.json --level Warning &
  pid=$!
fi
for _ in $(seq 500); do [[ -S /sock/v.sock ]] && break; sleep 0.01; done
chmod 666 /sock/v.sock
wait $pid
