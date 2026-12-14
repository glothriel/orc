## Secret refs

A ref is `<store>:<key>`, split at the first colon. A bare name, an empty store or an empty key is an error. Secrets are never written in a config file: a ref key holds a ref that names where the value is. The stores are `env` (built in, below) and the secret stores that plugins contribute (`opconnect`, `op`, `bwserve`, `bwcli`); see [secrets](plugins/opconnect.md).

- **Lazy.** A ref is resolved at the use that needs it (a `prepare` run, a webhook check, a login, a client request), never when the control plane starts. An unreachable or failing store does not stop `orc cp`; it fails the uses that need it.
- **Cache.** A store's values are cached in memory per key for `cache_ttl` (default `1m`, set on the store's plugin). After that the store is read again; if that fails, the use fails (a `prepare` run answers 502). A stale value is never used, so a rotated secret is picked up within one `cache_ttl`. Concurrent reads of one key make one call to the store. Values are never logged. The `env` store is not cached.
- **Validation.** `orc validate --config` rejects a bare name, an unknown store and a store whose plugin is not configured, for every ref key of the control plane and of the worker. It reads no value.
- **Bootstrap.** The credential of a store plugin (`plugins.opconnect.token`) must be an `env:` ref. `plugins.bwserve` has no credential. `plugins.bwcli.client_id` and `plugins.bwcli.client_secret` must be `env:` refs; `plugins.bwcli.password_file` is a path, not a ref.
- **Worker and CLI.** A worker builds no plugins, so `cp.token` of `worker.yaml` and the `--password` flag of CLI commands take `env:` refs only.
