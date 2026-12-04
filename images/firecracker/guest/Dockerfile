# The guest's root filesystem: Alpine with dockerd (docker:dind), git,
# the agents' runtime and orc-guest. Exported to ext4 by build.sh.
FROM docker:29-dind
RUN apk add --no-cache iproute2 curl git bash coreutils ca-certificates \
    nodejs npm libstdc++ libgcc ripgrep e2fsprogs
# ACP agents the edge's runners start inside the sandbox (claude-agent-acp
# brings Claude Code's musl build through its SDK).
ARG CLAUDE_AGENT_ACP_VERSION=0.113.0
RUN npm install -g "@agentclientprotocol/claude-agent-acp@${CLAUDE_AGENT_ACP_VERSION}" \
    && npm cache clean --force
COPY orc-init orc-guest /sbin/
RUN chmod +x /sbin/orc-init /sbin/orc-guest
