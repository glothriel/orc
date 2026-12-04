# Model providers and API keys

Agents run on edges, usually in a sandbox. The edge does not hold provider API keys, and neither does the sandbox. The CP does, and forwards the sandbox's requests to the provider with the key added. This is the `egress` section of `orc.yaml`; the edge's `sandbox.services` says which entries a sandbox may call. See [sandboxes](../setup/sandboxes.md).

## 1. Add the key to the CP

Export the key where the CP runs, then add an `egress` entry with `value_env` naming the variable:

```yaml
egress:
  anthropic:
    url: https://api.anthropic.com
    header: x-api-key
    value_env: ANTHROPIC_API_KEY
  openai:
    url: https://api.openai.com
    header: Authorization
    prefix: "Bearer "
    value_env: OPENAI_API_KEY
```

Keys of an `http` entry (the default `kind`):

- `url`: absolute base URL of the provider.
- `header` and `value_env`: the credential header and the variable holding its value (both required).
- `prefix`: put before the value, for example `"Bearer "`.
- `headers`: map of extra headers added to every request (for example `anthropic-version`).

The service name (`anthropic`, `openai`) is what the sandbox calls; it can be anything. `repos` and `push_branches` are not allowed on an `http` entry.

## 2. Allow it on the edge

```yaml
sandbox:
  driver: firecracker
  services: [anthropic, openai, git]
```

Inside the sandbox each service is served on `127.0.0.1` through the edge's gateway. The edge sets the variables the usual clients read, with a per-sandbox placeholder token instead of the key: `ANTHROPIC_BASE_URL` and `ANTHROPIC_API_KEY` for the service named `anthropic`; `OPENAI_BASE_URL` (with `/v1`) and `OPENAI_API_KEY` for `openai`; git's `insteadOf` for `git`; and for any service `ORC_SERVICE_<NAME>` (upper case, `-` as `_`) with its base URL. So name the entries `anthropic` and `openai` for those clients to work unchanged. The request leaves through the CP, which replaces the credential with the real one. A service not listed in `services` is unreachable.

A Claude subscription token (`claude setup-token`) instead of an API key:

```yaml
egress:
  anthropic:
    url: https://api.anthropic.com
    header: Authorization
    prefix: "Bearer "
    value_env: CLAUDE_CODE_OAUTH_TOKEN
    headers: { anthropic-beta: oauth-2025-04-20 }
```

## 3. Runners without a sandbox

With `sandbox.driver: host` (the default) the agent runs as the edge's user and uses whatever credentials that user has: set them in the runner's `env` in `edge.yaml` or in the user's login. That is the only case where a key lives on an edge, so use it only for local work.

```yaml
runners:
  claude:
    command: claude-agent-acp
    env: { ANTHROPIC_API_KEY: "..." }   # host driver only; avoid committing it
```

## Git

`kind: git` entries (see [configuration](../configuration.md#egress)) give sandboxes git over the CP with the `github` token; see [GitHub](github.md).
