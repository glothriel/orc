# The host side of one Firecracker sandbox: one container = one microVM,
# with its own network namespace (tap0 NATed to the container's eth0).
# The sandbox directory is mounted at /vm, the rootfs directory at /rootfs and the boot directory at /boot.
FROM debian:trixie-slim
RUN apt-get update && apt-get install -y --no-install-recommends iproute2 iptables e2fsprogs util-linux zstd curl ca-certificates \
 && rm -rf /var/lib/apt/lists/*
# The firecracker binary ships in the image (R11).
ARG FC_VERSION=v1.18.0
ARG TARGETARCH
RUN arch=$([ "${TARGETARCH:-amd64}" = arm64 ] && echo aarch64 || echo x86_64) \
 && curl -fL "https://github.com/firecracker-microvm/firecracker/releases/download/$FC_VERSION/firecracker-$FC_VERSION-$arch.tgz" \
    | tar xz -O "release-$FC_VERSION-$arch/firecracker-$FC_VERSION-$arch" > /usr/local/bin/firecracker \
 && chmod +x /usr/local/bin/firecracker \
 && apt-get purge -y curl && apt-get autoremove -y
COPY run.sh /usr/local/bin/run.sh
RUN chmod +x /usr/local/bin/run.sh
ENTRYPOINT ["/usr/local/bin/run.sh"]
