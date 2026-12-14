A [ref](../../configuration.md#secret-refs) `opconnect:...` reads a value from a secret store instead of an environment variable. The store is a plugin: configure `plugins.opconnect` and every ref key of the control plane, and `secret(ref)` in a `prepare` script, can use it. Resolution is lazy and cached, see [configuration](../../configuration.md#secret-refs): an unreachable store never stops `orc cp`, the cache lasts `cache_ttl` (default `1m`), and there is no stale value.

The store's own credential is an `env:` ref: a store cannot be its own bootstrap.

The plugin reads from a [1Password Connect](https://developer.1password.com/docs/connect/) server over its REST API. It needs no SDK, so it is in every orc build. The operator runs the Connect server beside the control plane; orc does not start it.

```yaml
plugins:
  opconnect:
    url: http://127.0.0.1:8080   # optional, the default
    token: "env:OP_CONNECT_TOKEN" # required, env: only
    cache_ttl: 1m                # optional
```

Every key is in the [config reference](../config/orc.plugins.opconnect.md).

Ref forms: `opconnect:<vault>/<item>/<field>` and `opconnect:<vault>/<item>/<section>/<field>`. Vault and item are an exact name (title) or an id; a field and a section are a label or an id. The ref must name exactly one field, otherwise the error names the ref. Names containing `/` are not supported.

```yaml
plugins:
  github:
    token: "opconnect:ci/github/token"
proxies:
  anthropic:
    url: https://api.anthropic.com
    prepare: |
      req.headers["x-api-key"] = secret("opconnect:ci/anthropic/api-key");
```

Errors: 401 and 403 say the token is invalid or lacks access to the vault; 404 says the vault or item was not found; a refused connection says 1Password Connect is not running at `url`. No error contains the token, a response body or a value.

## Creating the Connect server and token

With the [1Password CLI](https://developer.1password.com/docs/cli/) (or in the 1Password web app under Developer, Infrastructure Secrets):

```sh
op connect server create orc --vaults ci          # writes 1password-credentials.json
op connect token create orc-cp --server orc --vault ci,read   # prints the token
```

The token gets read access to one vault (`ci`) only; give it no write access. Export the token as `OP_CONNECT_TOKEN` for `orc cp`.

## Running Connect with docker compose

```yaml
services:
  connect-api:
    image: 1password/connect-api:latest
    ports: ["127.0.0.1:8080:8080"]
    volumes:
      - ./1password-credentials.json:/home/opuser/.op/1password-credentials.json
      - op-data:/home/opuser/.op/data
  connect-sync:
    image: 1password/connect-sync:latest
    ports: ["127.0.0.1:8081:8080"]
    volumes:
      - ./1password-credentials.json:/home/opuser/.op/1password-credentials.json
      - op-data:/home/opuser/.op/data
volumes:
  op-data:
```

Both containers listen on `127.0.0.1` only: the Connect token is the only protection, so keep the port off other hosts. The credentials file must be readable by the container user.

