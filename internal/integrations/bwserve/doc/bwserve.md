A [ref](../../configuration.md#secret-refs) `bwserve:...` reads a value from a secret store instead of an environment variable. The store is a plugin: configure `plugins.bwserve` and every ref key of the control plane, and `secret(ref)` in a `prepare` script, can use it. Resolution is lazy and cached, see [configuration](../../configuration.md#secret-refs): an unreachable store never stops `orc cp`, the cache lasts `cache_ttl` (default `1m`), and there is no stale value.

The store's own credential is an `env:` ref: a store cannot be its own bootstrap.

Bitwarden has two stores, `bwserve` and `bwcli`; both read `<item>/<field>` refs, work with any Bitwarden account (free and Families plans included) and with Vaultwarden.

- Pick `bwserve` when you already run, or want to run, `bw serve` under your own supervisor (systemd), and want orc to hold no Bitwarden secret. The cost: an unauthenticated localhost port that exposes the whole vault.
- Pick [`bwcli`](bwcli.md) when you want no listening port and one process to manage. The cost: orc holds a file with the master password and an API key in its environment.

The `bwserve` plugin reads from `bw serve`, the local server of the Bitwarden CLI (the Vault Management API over HTTP). It works with any Bitwarden account, including the free and Families plans, and with Vaultwarden. The operator runs `bw serve` beside the control plane, logged in and unlocked; orc does not start, log in to or unlock it.

```yaml
plugins:
  bwserve:
    url: http://127.0.0.1:8087   # optional, the default
    cache_ttl: 1m                # optional
```

Every key is in the [config reference](../config/orc.plugins.bwserve.md). `bw serve` serves its local copy of the vault, so before a fetch orc calls `POST /sync` when the last successful sync is older than `cache_ttl`; concurrent fetches share one sync, and a failed sync fails the fetch.

There is no token. **`bw serve` has no authentication of its own: anything that can reach its port can read the whole vault.** It must listen on localhost only, on a host with no other users.

Ref form: `bwserve:<item>/<field>`.

- `<item>` is an item id or an exact item name. A name must match exactly one item; no match or several matches is an error naming the ref. Names may contain `/`: the ref is split at the last `/`.
- `<field>` is `username`, `password`, `notes`, `totp` or the name of a custom field. A missing field is an error naming the ref.

```yaml
plugins:
  slack:
    bot_token: "bwserve:slack/bot-token"
    signing_secret: "env:SLACK_SIGNING_SECRET"
```

Errors: a locked vault says to unlock `bw serve`; a refused connection says that `bw serve` is not running at `url`. No error contains a value.

## Running `bw serve` with systemd

```ini
# /etc/systemd/system/bw-serve.service
[Unit]
Description=Bitwarden CLI server for orc
After=network-online.target

[Service]
User=bw
Environment=BITWARDENCLI_APPDATA_DIR=/var/lib/bw
# BW_CLIENTID, BW_CLIENTSECRET (API key) and BW_PASSWORD (master password)
EnvironmentFile=/etc/bw-serve.env
ExecStartPre=/usr/local/bin/bw login --apikey
ExecStartPre=/bin/sh -c '/usr/local/bin/bw unlock --passwordenv BW_PASSWORD --raw > /run/bw-serve/session'
ExecStart=/bin/sh -c 'BW_SESSION=$(cat /run/bw-serve/session) exec /usr/local/bin/bw serve --hostname 127.0.0.1 --port 8087'
RuntimeDirectory=bw-serve
Restart=on-failure

[Install]
WantedBy=multi-user.target
```

Keep `/etc/bw-serve.env` readable by `bw` only. To read the master password from a file instead, use `ExecStartPre=/bin/sh -c '/usr/local/bin/bw unlock --passwordfile /etc/bw-password --raw > /run/bw-serve/session'`. A restart of the unit logs in again; if `bw login` reports an existing login, run `bw logout` first.

