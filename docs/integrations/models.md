# Model providers and API keys

Agents run on edges, usually in a sandbox. The edge does not hold provider API keys, and neither does the sandbox. The CP does, and forwards the sandbox's requests to the provider with the key added. This is the `proxies` section of `orc.yaml`; the edge's `sandbox.proxies` says which proxies a sandbox may call. See [sandboxes](../setup/sandboxes.md).

## 1. Add the key to the CP

Export the key where the CP runs (or keep it in a store, see [secrets](secrets.md)), then add a proxy whose `prepare` script reads it with `secret`:

```yaml
proxies:
  anthropic:
    url: https://api.anthropic.com
    prepare: |
      req.headers["x-api-key"] = secret("env:ANTHROPIC_API_KEY");
      req.headers["anthropic-version"] = "2023-06-01";
  openai:
    url: https://api.openai.com
    prepare: |
      req.headers["Authorization"] = "Bearer " + secret("env:OPENAI_API_KEY");
```

`url` is the provider's absolute base URL. `secret(ref)` is the value of a [ref](../configuration.md#secret-refs): `env:NAME` is the CP's environment variable; an unset one fails the request with 502. What else a script sees: [configuration](../configuration.md#proxies). The proxy name (`anthropic`, `openai`) is what the edge's `sandbox.proxies` refers to; it can be anything.

## 2. Allow it on the edge

```yaml
sandbox:
  driver: firecracker
  proxies:
    - name: anthropic
      env: |
        return { ANTHROPIC_BASE_URL: url, ANTHROPIC_API_KEY: token };
    - name: openai
      env: |
        return { OPENAI_BASE_URL: url + "/v1", OPENAI_API_KEY: token };
```

Inside the sandbox each proxy is served on `127.0.0.1` through the edge's gateway. At every grant the `env` script gets `url` (the gateway's address) and `token` (a per-job placeholder instead of the key) and returns the variables the sandbox's commands get, here the ones the usual clients read. `env` is the only source of a sandbox's variables. The request leaves through the CP, which runs the proxy's `prepare` and adds the real credential. An agent reaches a model proxy only when `agents.<name>.sandbox.egress` (or the workflow or node `sandbox.egress`) names it: the grant of its jobs holds those gateways, and the others answer 403. A proxy not listed in `sandbox.proxies` is unreachable, and the CP rejects an edge that lists one it does not have.

A Claude subscription token (`claude setup-token`) instead of an API key:

```yaml
proxies:
  anthropic:
    url: https://api.anthropic.com
    prepare: |
      req.headers["Authorization"] = "Bearer " + secret("env:CLAUDE_CODE_OAUTH_TOKEN");
      const beta = (req.headers["anthropic-beta"] || "").split(",").map(f => f.trim()).filter(Boolean);
      if (!beta.includes("oauth-2025-04-20")) beta.push("oauth-2025-04-20");
      req.headers["anthropic-beta"] = beta.join(",");
```

## 3. Agents without a sandbox

With `sandbox.driver: host` (the default) the agent runs as the edge's user and uses whatever credentials that user has: set them in the agent's `env` in `edge.yaml` or in the user's login. That is the only case where a key lives on an edge, so use it only for local work.

```yaml
agents:
  claude:
    command: claude-agent-acp
    env: { ANTHROPIC_API_KEY: "..." }   # host driver only; avoid committing it
```

## Git

A proxy whose script calls `github.token()` gives sandboxes git over the CP (see [configuration](../configuration.md#proxies)); see [GitHub](github.md).
