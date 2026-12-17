# Setup: agents

An agent is a program that speaks [ACP](https://agentclientprotocol.com), set up under `agents` in `worker.yaml`. With the `host` driver it must be on the worker's `PATH`, with `firecracker` in the [sandbox image](sandboxes.md#your-own-sandbox-image).

```yaml
# worker.yaml
agents:
  claude: { command: claude-agent-acp }
  opencode: { command: opencode, args: [acp], default: true }
```

An `agent` node picks one with `agent: opencode`. Without `agent` it gets the worker's default agent: the one with `default: true`, else the first in the file.

Keep the names `claude` and `opencode`: orc detects [usage limits](../reference/nodes/agent.md#the-limit-port) and places [skills](../skills.md#skill-format-by-agent-kind) by them.

## Claude

```sh
npm install -g @agentclientprotocol/claude-agent-acp
```

With `host`, the login of Claude Code on the machine is used. In a sandbox the key stays on the control plane: see the [anthropic plugin](../reference/plugins/anthropic.md).

## opencode

ACP is built in, no adapter is needed:

```sh
curl -fsSL https://opencode.ai/install | bash
opencode auth login
```

```yaml
# worker.yaml
agents:
  opencode: { command: opencode, args: [acp] }
```
