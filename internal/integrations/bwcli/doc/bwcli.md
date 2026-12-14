A [ref](../../configuration.md#secret-refs) `bwcli:...` reads a value from a secret store instead of an environment variable. The store is a plugin: configure `plugins.bwcli` and every ref key of the control plane, and `secret(ref)` in a `prepare` script, can use it. Resolution is lazy and cached, see [configuration](../../configuration.md#secret-refs): an unreachable store never stops `orc cp`, the cache lasts `cache_ttl` (default `1m`), and there is no stale value.

The store's own credential is an `env:` ref: a store cannot be its own bootstrap.

Bitwarden has two stores, `bwserve` and `bwcli`; both read `<item>/<field>` refs, work with any Bitwarden account (free and Families plans included) and with Vaultwarden. Pick `bwcli` when you want no listening port and one process to manage; the cost is that orc holds a file with the master password and an API key in its environment. Pick [`bwserve`](bwserve.md) to hold no Bitwarden secret in orc.

The `bwcli` plugin has the control plane exec `bw` itself, with a file that holds the master password, so no `bw serve` has to listen.

```yaml
plugins:
  bwcli:
    password_file: /etc/orc/bw-master-password   # absolute, mode 0600
    client_id: env:BW_CLIENTID                   # an env: ref
    client_secret: env:BW_CLIENTSECRET           # an env: ref
    server: https://vault.example.com            # optional
    binary: bw                                   # optional, the default
    cache_ttl: 1m                                # optional
```

Every key is in the [config reference](../config/orc.plugins.bwcli.md).

- On first use orc runs `bw config server` (when `server` is set) and `bw login --apikey` (when `bw status` says unauthenticated), then `bw unlock --passwordfile`. The session stays in memory and goes to later commands as `BW_SESSION`. Nothing runs at start; a failure fails only that use, and the next use tries again.
- State of `bw` is kept in `<data_dir>/bwcli` (`BITWARDENCLI_APPDATA_DIR`, mode 0700).
- Before a fetch orc runs `bw sync` when the last sync is older than `cache_ttl`; concurrent fetches share one. A "locked" or "not logged in" answer renews the session once and retries once.
- A `password_file` that group or others can read is refused at use. `orc validate --config` rejects a relative `password_file` and a `client_id` or `client_secret` that is not an `env:` ref.
- Errors name the ref, the `bw` subcommand and a fixed reason; the output of `bw` is never copied.

Ref form: `bwcli:<item>/<field>`, as for `bwserve`.

**The password file.** `password_file` holds the master password, which opens the whole Bitwarden account, not one item. Create it with mode 0600, owned by the user that runs `orc cp` (`install -m 0600 -o orc /dev/stdin /etc/orc/bw-master-password`); a file readable by group or others is refused. Anyone who can read the file, or the API key in the control plane's environment, can read everything the account can. So give orc its own Bitwarden account, not yours: put the secrets orc needs in an organisation with one collection, and share only that collection with the account. Then a leak exposes that collection and nothing else.

**`server`.** Set it for a Bitwarden server other than the US cloud: `https://vault.bitwarden.eu` for the EU cloud, or the URL of a self-hosted Vaultwarden or Bitwarden. It is applied by `bw config server` when `bw` is not yet logged in, so to change it later run `bw logout` with the same `BITWARDENCLI_APPDATA_DIR` (`<data_dir>/bwcli`).

