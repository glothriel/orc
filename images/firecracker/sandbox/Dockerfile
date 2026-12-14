# The sandbox image: Alpine with dockerd (docker:dind), git and the
# agents' runtime, without orc files (the initrd brings orc-sandboxd).
# Deployments build their own sandbox image FROM it (build-rootfs.sh turns
# it into the sandbox-rootfs artifact).
FROM docker:29-dind
RUN apk add --no-cache iproute2 curl git bash coreutils ca-certificates \
    nodejs npm libstdc++ libgcc ripgrep sudo
# The user agents, git and checks run as (orc-sandboxd looks up uid 1000),
# with passwordless sudo and access to the docker socket.
RUN (getent group docker >/dev/null || addgroup -S docker) \
    && addgroup -g 1000 orc \
    && adduser -D -u 1000 -G orc -h /home/orc -s /bin/bash orc \
    && addgroup orc docker \
    && echo 'orc ALL=(ALL) NOPASSWD:ALL' > /etc/sudoers.d/orc \
    && chmod 0440 /etc/sudoers.d/orc
# ACP agents the worker's agents start inside the sandbox (claude-agent-acp
# brings Claude Code's musl build through its SDK).
ARG CLAUDE_AGENT_ACP_VERSION=0.113.0
RUN npm install -g "@agentclientprotocol/claude-agent-acp@${CLAUDE_AGENT_ACP_VERSION}" \
    && npm cache clean --force
