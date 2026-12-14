A [ref](../../configuration.md#secret-refs) `op:...` reads a value from a secret store instead of an environment variable. The store is a plugin: configure `plugins.op` and every ref key of the control plane, and `secret(ref)` in a `prepare` script, can use it. Resolution is lazy and cached, see [configuration](../../configuration.md#secret-refs): an unreachable store never stops `orc cp`, the cache lasts `cache_ttl` (default `1m`), and there is no stale value.

The store's own credential is an `env:` ref: a store cannot be its own bootstrap.

The `op` plugin reads through the 1Password SDK with a [service account](https://developer.1password.com/docs/service-accounts/), with no server to run. It compiles only with `-tags op` (`go build -tags op ./cmd/orc`). The trade-off: the SDK adds about 23 MB and the wazero runtime to the binary, which is why the default and released builds leave it out. Use it only when you cannot run a Connect server.

A build without the tag rejects `plugins.op` and any `op:` ref (also in `orc validate --config`) with `this orc was built without the op store: rebuild with -tags op`.

```yaml
plugins:
  op:
    token: "env:OP_SERVICE_ACCOUNT_TOKEN"   # required, env: only
    cache_ttl: 1m                           # optional
```

Every key is in the [config reference](../config/orc.plugins.op.md).

Ref form: `op:<vault>/<item>/<field>`, passed to the SDK as `op://<vault>/<item>/<field>`. The SDK client is created on first use (about 3 seconds) and shared afterwards; concurrent first uses share one creation. A failed creation fails that use, and the next use tries again. An error names the ref, never a value.

