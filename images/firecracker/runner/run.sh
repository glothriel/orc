#!/bin/bash
# Runs the microVM of /vm/config.json; the VM's serial console is this
# container's output. Firecracker runs as root here, so its vsock socket
# is opened to the edge's user (the sandbox directory itself is private).
set -euo pipefail

ip tuntap add tap0 mode tap
ip addr add 172.16.0.1/30 dev tap0
ip link set tap0 up
iptables -t nat -A POSTROUTING -s 172.16.0.0/30 -o eth0 -j MASQUERADE
iptables -A FORWARD -i tap0 -o eth0 -j ACCEPT
iptables -A FORWARD -i eth0 -o tap0 -m conntrack --ctstate RELATED,ESTABLISHED -j ACCEPT

# vdb, the sandbox's writable disk, is formatted here before the VM starts, only
# when it holds no ext4 filesystem: a woken sandbox keeps its files
if [[ "$(blkid -p -o value -s TYPE /vm/disk.ext4 || true)" != ext4 ]]; then
  mkfs.ext4 -F -q -E lazy_itable_init=1,nodiscard /vm/disk.ext4
fi

rm -f /sock/v.sock
firecracker --no-api --config-file /vm/config.json --level Warning &
pid=$!
for _ in $(seq 500); do [[ -S /sock/v.sock ]] && break; sleep 0.01; done
chmod 666 /sock/v.sock
wait $pid
