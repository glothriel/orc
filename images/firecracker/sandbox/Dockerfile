# The sandbox image: Alpine with dockerd (docker:dind), git and the
# agents' runtime, without orc files (the initrd brings orc-sandboxd).
# Deployments build their own sandbox image FROM it (build-rootfs.sh turns
# it into the sandbox-rootfs artifact).
FROM docker:29-dind
RUN apk add --no-cache iproute2 curl git bash coreutils ca-certificates \
    nodejs npm libstdc++ libgcc ripgrep
# ACP agents the edge's runners start inside the sandbox (claude-agent-acp
# brings Claude Code's musl build through its SDK).
ARG CLAUDE_AGENT_ACP_VERSION=0.113.0
RUN npm install -g "@agentclientprotocol/claude-agent-acp@${CLAUDE_AGENT_ACP_VERSION}" \
    && npm cache clean --force
