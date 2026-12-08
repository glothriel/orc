# Secret stores: 1Password and Bitwarden

A [ref](../configuration.md#secret-refs) `opconnect:...`, `op:...`, `bwserve:...` or `bwcli:...` reads a value from a secret store instead of an environment variable. A store is a plugin: configure `plugins.opconnect`, `plugins.op` (build tag), `plugins.bwserve` or `plugins.bwcli` and every ref key of the control plane, and `secret(ref)` in a `prepare` script, can use it. Resolution is lazy and cached, see [configuration](../configuration.md#secret-refs): an unreachable store never stops `orc cp`, the cache lasts `cache_ttl` (default `1m`), and there is no stale value.

The store's own credential is an `env:` ref: a store cannot be its own bootstrap.

## 1Password through Connect (`opconnect`)

The `opconnect` plugin reads from a [1Password Connect](https://developer.1password.com/docs/connect/) server over its REST API. It needs no SDK, so it is in every orc build. The operator runs the Connect server beside the control plane; orc does not start it.

```yaml
plugins:
  opconnect:
    url: http://127.0.0.1:8080   # optional, the default
    token: "env:OP_CONNECT_TOKEN" # required, env: only
    cache_ttl: 1m                # optional
```

- `url`: where the Connect server listens.
- `token`: a Connect access token.
- `cache_ttl`: a non-negative Go duration, default `1m`. Vault ids, item ids and item bodies are cached for it, so fields of one item share one fetch.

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

### Creating the Connect server and token

With the [1Password CLI](https://developer.1password.com/docs/cli/) (or in the 1Password web app under Developer, Infrastructure Secrets):

```sh
op connect server create orc --vaults ci          # writes 1password-credentials.json
op connect token create orc-cp --server orc --vault ci,read   # prints the token
```

The token gets read access to one vault (`ci`) only; give it no write access. Export the token as `OP_CONNECT_TOKEN` for `orc cp`.

### Running Connect with docker compose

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

## 1Password through the SDK (`op`, build tag)

The `op` plugin reads through the 1Password SDK with a [service account](https://developer.1password.com/docs/service-accounts/), with no server to run. It compiles only with `-tags op` (`go build -tags op ./cmd/orc`). The trade-off: the SDK adds about 23 MB and the wazero runtime to the binary, which is why the default and released builds leave it out. Use it only when you cannot run a Connect server.

A build without the tag rejects `plugins.op` and any `op:` ref (also in `orc validate --config`) with `this orc was built without the op store: rebuild with -tags op`.

```yaml
plugins:
  op:
    token: "env:OP_SERVICE_ACCOUNT_TOKEN"   # required, env: only
    cache_ttl: 1m                           # optional
```

- `token`: a service account token.
- `cache_ttl`: a positive Go duration, default `1m`.

Ref form: `op:<vault>/<item>/<field>`, passed to the SDK as `op://<vault>/<item>/<field>`. The SDK client is created on first use (about 3 seconds) and shared afterwards; concurrent first uses share one creation. A failed creation fails that use, and the next use tries again. An error names the ref, never a value.

## Bitwarden: `bwserve` or `bwcli`

Orc has two Bitwarden stores. Both read `<item>/<field>` refs, work with any Bitwarden account (free and Families plans included) and with Vaultwarden.

- Pick `bwserve` when you already run, or want to run, `bw serve` under your own supervisor (systemd), and want orc to hold no Bitwarden secret. The cost: an unauthenticated localhost port that exposes the whole vault.
- Pick `bwcli` when you want no listening port and one process to manage. The cost: orc holds a file with the master password and an API key in its environment.

### `bwserve`

The `bwserve` plugin reads from `bw serve`, the local server of the Bitwarden CLI (the Vault Management API over HTTP). It works with any Bitwarden account, including the free and Families plans, and with Vaultwarden. The operator runs `bw serve` beside the control plane, logged in and unlocked; orc does not start, log in to or unlock it.

```yaml
plugins:
  bwserve:
    url: http://127.0.0.1:8087   # optional, the default
    cache_ttl: 1m                # optional
```

- `url`: where `bw serve` listens.
- `cache_ttl`: a positive Go duration, default `1m`. It is also how old the last sync may be: `bw serve` serves its local copy of the vault, so before a fetch orc calls `POST /sync` when the last successful sync is older than `cache_ttl`. Concurrent fetches share one sync. A failed sync fails the fetch.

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

#### Running `bw serve` with systemd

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

### `bwcli`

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

- On first use orc runs `bw config server` (when `server` is set) and `bw login --apikey` (when `bw status` says unauthenticated), then `bw unlock --passwordfile`. The session stays in memory and goes to later commands as `BW_SESSION`. Nothing runs at start; a failure fails only that use, and the next use tries again.
- State of `bw` is kept in `<data_dir>/bwcli` (`BITWARDENCLI_APPDATA_DIR`, mode 0700).
- Before a fetch orc runs `bw sync` when the last sync is older than `cache_ttl`; concurrent fetches share one. A "locked" or "not logged in" answer renews the session once and retries once.
- A `password_file` that group or others can read is refused at use. `orc validate --config` rejects a relative `password_file` and a `client_id` or `client_secret` that is not an `env:` ref.
- Errors name the ref, the `bw` subcommand and a fixed reason; the output of `bw` is never copied.

Ref form: `bwcli:<item>/<field>`, as for `bwserve`.

**The password file.** `password_file` holds the master password, which opens the whole Bitwarden account, not one item. Create it with mode 0600, owned by the user that runs `orc cp` (`install -m 0600 -o orc /dev/stdin /etc/orc/bw-master-password`); a file readable by group or others is refused. Anyone who can read the file, or the API key in the control plane's environment, can read everything the account can. So give orc its own Bitwarden account, not yours: put the secrets orc needs in an organisation with one collection, and share only that collection with the account. Then a leak exposes that collection and nothing else.

**`server`.** Set it for a Bitwarden server other than the US cloud: `https://vault.bitwarden.eu` for the EU cloud, or the URL of a self-hosted Vaultwarden or Bitwarden. It is applied by `bw config server` when `bw` is not yet logged in, so to change it later run `bw logout` with the same `BITWARDENCLI_APPDATA_DIR` (`<data_dir>/bwcli`).

## Checking

`orc validate --config orc.yaml` rejects an `opconnect:` ref when `plugins.opconnect` is not configured, an `op:` ref when `plugins.op` is not configured (or the build lacks `-tags op`), a `bwserve:` ref when `plugins.bwserve` is not, a `bwcli:` ref when `plugins.bwcli` is not, and a bare name or an unknown store anywhere. It reads no value and calls no store.
