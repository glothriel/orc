Agents run on workers, usually in a sandbox. The worker does not hold provider API keys, and neither does the sandbox. The CP does, and forwards the sandbox's requests to the provider with the key added. The plugin `anthropic` does this for the Anthropic API; `sandbox.access` says which proxies a job may call. See [sandboxes](../../setup/sandboxes.md).

## 1. Add the key to the CP

Configure the key where the CP runs, as a [ref](../../configuration.md#secret-refs) (`env:NAME` is the CP's environment variable; others come from a [secret store](opconnect.md)):

```yaml
plugins:
  anthropic:
    api_key: "env:ANTHROPIC_API_KEY"     # or oauth_token: "env:CLAUDE_CODE_OAUTH_TOKEN"
```

`anthropic` takes exactly one of `api_key` and `oauth_token` (a Claude subscription token from `claude setup-token`; sent as a bearer token). The CP drops the sandbox's credential headers and adds the key when the request arrives, so an unset or failing ref answers 502 naming the proxy. The proxy takes no settings: `anthropic: {}`.

## 2. Grant it to the agent

```yaml
# worker.yaml
agents:
  claude: { command: claude-agent-acp, sandbox: { access: { anthropic: {} } } }
```

`sandbox.access` maps a proxy name to its settings. The proxy's sandbox side is built in: the proxy claims `api.anthropic.com`, which the sandbox reaches through `HTTPS_PROXY`, and a job gets a dummy `ANTHROPIC_API_KEY` (not the key). The worker needs no `sandbox.proxies` entry. A job reaches only the proxies of its grant, the union of the agent's, the workflow's and the node's `sandbox.access` (see [workflows](../../workflows.md#sandbox-access)); the other gateways answer 403 naming the missing `sandbox.access` entry. With the `host` driver the entry is accepted but not enforced.

A provider of your own (another model API) is a hand-written proxy: an entry of `proxies` on the CP and of `sandbox.proxies` on the worker, see [configuration](../../configuration.md#proxies). The [openai plugin](openai.md) does the same for the OpenAI API.

## 3. Agents without a sandbox

With `sandbox.driver: host` (the default) the agent runs as the worker's user and uses whatever credentials that user has: set them in the agent's `env` in `worker.yaml` or in the user's login. That is the only case where a key lives on a worker, so use it only for local work.

```yaml
agents:
  claude:
    command: claude-agent-acp
    env: { ANTHROPIC_API_KEY: "..." }   # host driver only; avoid committing it
```
