# Secret stores: 1Password and Bitwarden

A [ref](../configuration.md#secret-refs) `op:...` or `bw:...` reads a value from a secret store instead of an environment variable. A store is a plugin: configure `plugins.op` or `plugins.bw` and every ref key of the control plane, and `secret(ref)` in a `prepare` script, can use it. Resolution is lazy and cached, see [configuration](../configuration.md#secret-refs): an unreachable store never stops `orc cp`, the cache lasts `cache_ttl` (default `1m`), and there is no stale value.

The store's own credential is an `env:` ref: a store cannot be its own bootstrap.

## 1Password (`op`)

```yaml
plugins:
  op:
    token: "env:OP_SERVICE_ACCOUNT_TOKEN"   # required, env: only
    cache_ttl: 1m                           # optional
```

- `token`: a [service account](https://developer.1password.com/docs/service-accounts/) token.
- `cache_ttl`: a positive Go duration, default `1m`.

Ref form: `op:<vault>/<item>/<field>`, passed to the 1Password SDK as `op://<vault>/<item>/<field>`.

```yaml
plugins:
  github:
    token: "op:ci/github/token"
proxies:
  anthropic:
    url: https://api.anthropic.com
    prepare: |
      req.headers["x-api-key"] = secret("op:ci/anthropic/api-key");
```

The SDK client is created on first use (about 3 seconds) and shared afterwards; concurrent first uses share one creation. A failed creation fails that use, and the next use tries again. An error names the ref (`op:ci/github/token`), never a value.

## Bitwarden Secrets Manager (`bw`)

```yaml
plugins:
  bw:
    access_token: "env:BWS_ACCESS_TOKEN"   # required, env: only
    api_url: https://api.bitwarden.com     # optional, the US endpoint
    identity_url: https://identity.bitwarden.com
    cache_ttl: 1m                          # optional
```

- `access_token`: a machine account access token.
- `api_url`, `identity_url`: default to the US endpoints; set them for the EU cloud or a self-hosted server.
- `cache_ttl`: a positive Go duration, default `1m`.

Ref form: `bw:<secret id>`, the UUID of a secret in Secrets Manager.

```yaml
plugins:
  slack:
    bot_token: "bw:0a1b2c3d-0000-4000-8000-000000000000"
    signing_secret: "env:SLACK_SIGNING_SECRET"
```

The client is written in Go without the Bitwarden SDK: [the protocol it implements](bitwarden-protocol.md). It logs in on first use, again when the bearer token expires and once on a 401. Errors never contain the access token or a value.

## Checking

`orc validate --config orc.yaml` rejects an `op:` ref when `plugins.op` is not configured and a `bw:` ref when `plugins.bw` is not, and a bare name or an unknown store anywhere. It reads no value and calls no store.
