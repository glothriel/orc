# The host side of one Firecracker sandbox: one container = one microVM,
# with its own network namespace (tap0 NATed to the container's eth0).
# The sandbox directory is mounted at /vm, the assets at /assets.
FROM debian:trixie-slim
RUN apt-get update && apt-get install -y --no-install-recommends iproute2 iptables e2fsprogs \
 && rm -rf /var/lib/apt/lists/*
COPY run.sh /usr/local/bin/run.sh
RUN chmod +x /usr/local/bin/run.sh
ENTRYPOINT ["/usr/local/bin/run.sh"]
