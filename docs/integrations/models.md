# Model providers and API keys

Agents run on edges, usually in a sandbox. The edge does not hold provider API keys, and neither does the sandbox. The CP does, and forwards the sandbox's requests to the provider with the key added. The plugins `anthropic` and `openai` do this; `sandbox.egress` says which proxies a job may call. See [sandboxes](../setup/sandboxes.md).

## 1. Add the key to the CP

The plugins `anthropic` and `openai` provide the proxies `anthropic` and `openai`. Configure the key where the CP runs, as a [ref](../configuration.md#secret-refs) (`env:NAME` is the CP's environment variable; others come from a [store](secrets.md)):

```yaml
plugins:
  anthropic:
    api_key: "env:ANTHROPIC_API_KEY"     # or oauth_token: "env:CLAUDE_CODE_OAUTH_TOKEN"
  openai:
    api_key: "env:OPENAI_API_KEY"
```

`anthropic` takes exactly one of `api_key` and `oauth_token` (a Claude subscription token from `claude setup-token`; sent as a bearer token); `openai` takes `api_key`. The CP drops the sandbox's credential headers and adds the key when the request arrives, so an unset or failing ref answers 502 naming the proxy. The proxies take no settings: `anthropic: {}`.

## 2. Grant it to the agent

```yaml
# edge.yaml
agents:
  claude: { command: claude-agent-acp, sandbox: { egress: { anthropic: {} } } }
```

`sandbox.egress` maps a proxy name to its settings. The proxy's sandbox side is built in: with `anthropic` a job gets `ANTHROPIC_BASE_URL` (the gateway's address) and `ANTHROPIC_API_KEY` (the job's token, not the key); `openai` sets `OPENAI_BASE_URL` (the gateway plus `/v1`) and `OPENAI_API_KEY`. The edge needs no `sandbox.proxies` entry. A job reaches only the proxies of its grant, the union of the agent's, the workflow's and the node's `sandbox.egress` (see [workflows](../workflows.md#sandbox-egress)); the other gateways answer 403 naming the missing `sandbox.egress` entry. With the `host` driver the entry is accepted but not enforced.

A provider of your own (another model API) is a hand-written proxy: an entry of `proxies` on the CP and of `sandbox.proxies` on the edge, see [configuration](../configuration.md#proxies).

## 3. Agents without a sandbox

With `sandbox.driver: host` (the default) the agent runs as the edge's user and uses whatever credentials that user has: set them in the agent's `env` in `edge.yaml` or in the user's login. That is the only case where a key lives on an edge, so use it only for local work.

```yaml
agents:
  claude:
    command: claude-agent-acp
    env: { ANTHROPIC_API_KEY: "..." }   # host driver only; avoid committing it
```

## Git

The github plugin provides the proxy `github`, which gives every sandbox git over the CP for the workspace's repositories; see [GitHub](github.md#sandbox-egress).
