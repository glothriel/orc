# Configuration

Two files configure orc: `orc.yaml` for the control plane (CP) and `edge.yaml` for an edge. `orc dev` reads both (`--config`, `--edge`); `orc cp` reads `orc.yaml`, `orc edge` and `orc sandbox run` read `edge.yaml`. See [setup](setup/dev.md) for how they are run.

Rules for both files:

- Unknown keys are errors (the message shows the line).
- Relative paths are relative to the config file; `~/` is the home directory.
- Secrets are never written in the file: a ref key holds a [ref](#secret-refs) (`env:NAME`, `opconnect:...`, `op:...`, `bwserve:...`, `bwcli:...`) that names where the value is. Refs are resolved when used, never at start; the table [below](#ref-keys) lists every ref key.
- Durations are Go durations (`30s`, `5m`) and must be positive.
- Repository lists take `org/name` or `org/*`.

## Secret refs

A ref is `<store>:<key>`, split at the first colon. A bare name, an empty store or an empty key is an error.

| Store | Key | Where the value is |
|---|---|---|
| `env` | `NAME` | The environment variable `NAME` of the process that reads the ref. Built in; an unset or empty variable is an error naming it. Not cached. |
| `opconnect` | `<vault>/<item>/<field>` or `<vault>/<item>/<section>/<field>` | 1Password, through a 1Password Connect server, with `plugins.opconnect`. See [secrets](integrations/secrets.md). |
| `op` | `<vault>/<item>/<field>` | 1Password through the SDK, with `plugins.op`. Only in an orc built with `-tags op`. See [secrets](integrations/secrets.md). |
| `bwserve` | `<item>/<field>` | Bitwarden, through `bw serve`, with `plugins.bwserve`. See [secrets](integrations/secrets.md). |
| `bwcli` | `<item>/<field>` | Bitwarden, through `bw` run with a password file, with `plugins.bwcli`. See [secrets](integrations/secrets.md). |

- **Lazy.** A ref is resolved at the use that needs it (a `prepare` run, a webhook check, a login, a client request), never when the control plane starts. An unreachable or failing store does not stop `orc cp`; it fails the uses that need it.
- **Cache.** A store's values are cached in memory per key for `cache_ttl` (default `1m`, set on the store's plugin). After that the store is read again; if that fails, the use fails (a `prepare` run answers 502). A stale value is never used, so a rotated secret is picked up within one `cache_ttl`. Concurrent reads of one key make one call to the store. Values are never logged.
- **Validation.** `orc validate --config` rejects a bare name, an unknown store and a store whose plugin is not configured, for every ref key of the control plane and of the edge. It reads no value.
- **Bootstrap.** The credential of a store plugin (`plugins.opconnect.token`) must be an `env:` ref. `plugins.bwserve` has no credential. `plugins.bwcli.client_id` and `plugins.bwcli.client_secret` must be `env:` refs; `plugins.bwcli.password_file` is a path, not a ref.
- **Edge and CLI.** An edge builds no plugins, so `cp.token` of `edge.yaml` and the `--password` flag of CLI commands take `env:` refs only.

## orc.yaml

```yaml
listen: { http: "127.0.0.1:8080", grpc: "127.0.0.1:9090" }
data_dir: data
workflows_dir: workflows
manifests_dir: manifests
auth: { username: admin, password: "env:ORC_UI_PASSWORD" }
edges:
  - { id: laptop, token: "env:ORC_EDGE_TOKEN" }
plugins:
  jira: { ... }   # integrations/jira.md
  github: { ... } # integrations/github.md, plugins.md
  slack: { ... }  # integrations/slack.md
proxies: { ... }  # below
dbos: { poll_interval: 1s }
```

| Key | Default | Meaning |
|---|---|---|
| `listen.http` | none | Address of the HTTP API, the UI, `/hooks/` and `/healthz`. |
| `listen.grpc` | `:9090` | gRPC address edges connect to (`orc cp`; `orc dev` runs the edge in-process). |
| `data_dir` | `data` | SQLite database and DBOS state. |
| `workflows_dir` | required | Workflows, `lib/` and central manifests. Usually a checkout of the config repository. |
| `manifests_dir` | `manifests` | Central [manifests](manifest.md), relative to `workflows_dir`, no `..`. |
| `ui.title` | `orc` | Title of the web UI, instead of "orc". Trimmed and cut to 64 characters (with a warning). |
| `ui.icon` | none | SVG or PNG file (up to 256 KB) shown beside the title and as the favicon, relative to the config file, `~/` allowed. A missing, unreadable, too large or other file logs a warning and the UI keeps its default icon. |
| `auth.username` | none | HTTP Basic user for the API and UI. |
| `auth.password` | required unless `auth.proxy` is set | Ref to the password, resolved on each login. Without it, Basic is off. |
| `auth.proxy` | none | Trust an authenticating proxy: `email_header` (e.g. `X-Forwarded-Email`), `groups_header`, `emails`, `groups`. A request carrying the email header is allowed when its email or a group is listed; both lists empty allows any email. orc trusts these headers, so run it only behind the proxy and pass `/hooks/` through unauthenticated (webhooks carry their own secrets). |
| `edges[].id`, `edges[].token` | none | One entry per edge that may connect (`orc cp`): its id and a ref to its bearer token, resolved when the edge connects or sends a request. Both required. |
| `plugins.jira.*` | section absent | See [Jira](integrations/jira.md): `base_url`, `email`, `token`, `bot_account_id`, `webhook_token`, `jql`, `poll_interval`, `projects`. |
| `plugins.slack.*` | section absent | See [Slack](integrations/slack.md) and [plugins](plugins.md): `api_url`, `bot_token`, `signing_secret`, `channels`, `users`. |
| `plugins.opconnect.*`, `plugins.op.*`, `plugins.bwserve.*`, `plugins.bwcli.*` | section absent | Secret stores, see [secrets](integrations/secrets.md): `token` (an `env:` ref) for `opconnect` and `op`, `url` for `opconnect` (default `http://127.0.0.1:8080`) and `bwserve`, `password_file`, `client_id`, `client_secret`, `server` and `binary` for `bwcli`, and `cache_ttl` for all. `plugins.op` exists only in an orc built with `-tags op`. |
| `plugins.oci.*` | section absent | `registries` (name to `url`, `username`, `password`): one read-only proxy `oci-<name>` per registry, and `oci.token`; see [OCI registries](integrations/oci.md). |
| `proxies.<name>.*` | none | Outside services edges reach through the CP: `url` and `prepare`; below. A plugin can provide a proxy of its own (the jira plugin provides `jira`), which needs no entry. |
| `dbos.poll_interval` | `1s` | How often DBOS looks for messages written by another process. |

`/healthz` answers `ok` without authentication.

### proxies

`proxies` maps a name to an outside service an edge's sandbox may reach through the CP; an edge's `sandbox.proxies` lists the names it uses. Each proxy has an absolute `url` and a `prepare` script: the body of a JavaScript function that runs on every request, sets the credentials and may refuse it.

A plugin can provide a proxy under its own name: `anthropic` and `openai` (the model providers), `github` and `github-actions`, `jira` and `oci-<registry>`. A hand-written proxy cannot take a plugin's name: that is a config error on the CP and on the edge. A job reaches a proxy only through [`sandbox.egress`](workflows.md#sandbox-egress); a name that is neither a plugin's proxy nor in `proxies` fails `orc validate` and start. The jira plugin provides `jira`, which adds the Jira credentials and allows only the requests the `jira.read` and `jira.write` capabilities use. Listing it in an edge's `sandbox.proxies` exposes those requests, `PUT` on every issue included, to the sandbox without the tools' rules; see [Jira](integrations/jira.md#5-agents-capabilities-and-the-proxy).

```yaml
proxies:
  mistral:
    url: https://api.mistral.ai
    prepare: |
      // access.egress holds this proxy's sandbox.egress settings
      req.headers["Authorization"] = "Bearer " + secret("env:MISTRAL_API_KEY");
  repo-mirror:
    url: https://github.com
    prepare: |
      if (!access.repos.includes("acme/api")) refuse("not for this workspace");
      req.headers["Authorization"] = "Basic " + btoa("x-access-token:" + github.token());
```

| Key | Meaning |
|---|---|
| `url` | Absolute URL, required. The request goes there: its path prefix first, then `req.path`. The sandbox's credential headers are removed before `prepare` runs. |
| `prepare` | Required; compiled at start and by `orc validate --config`, so a syntax error fails there. |

What `prepare` sees:

| Name | Meaning |
|---|---|
| `req` | The request: `method`, `path`, `query` (a map; a request that repeats a query parameter is refused), `headers` (a map whose keys are case-insensitive: read, set and delete a header in any spelling). `path` and `headers` can be set; the body is not visible and passes untouched. |
| `access` | What the job's grant allows: `job`; `push`, a list of `{repo, branch}` the job may push to (agents and chats have an empty list, read only); `repos`, the workspace's repositories (`owner/name`); and `egress`, the `sandbox.egress` settings of this proxy only (a hand-written proxy reads its settings from `access.egress`). The CP does not enforce the grant of other gateways; the edge's gateway does. |
| `secret(ref)` | The value of a [ref](#secret-refs): `secret("env:ANTHROPIC_API_KEY")`, `secret("op:vault/item/field")`. A bare name, an unknown store or a failing store is an error. A script has no other access to the environment. |
| `refuse(msg)` | Ends the request with 403 and the message. |
| `git.pushRefs(req)` | The refs a git push (`git-receive-pack`) updates, read from the start of the body while it stays a stream. A compressed or malformed body, or more than 1000 ref updates, is refused. |
| `github.token()` | A function of a plugin (`<plugin>.<function>`): the App installation token or the personal access token of `plugins.github`. Plugins contribute these functions, see [plugins](plugins.md). |
| `oci.token(args)` | A function of the `oci` plugin: a registry bearer token, see [below](#oci-registries-through-a-proxy). |
| `btoa(s)` | Base64 of a string. `eval`, `Function`, `new Date()` with no argument, `Date.now` and `Math.random` throw; scripts run in strict mode. |

A script that throws, runs longer than 2 seconds of its own JavaScript, or calls a function that fails or takes over 30 seconds answers 502 naming the proxy; `refuse` answers 403. A proxy runs one request's script at a time. Provider keys: [models](integrations/models.md).

### OCI registries through a proxy

`oci.token({realm, service, path, username, password})` returns a bearer token of a registry's token realm, so a sandbox can pull from a private registry (ACR, Docker Hub) with no credential in it. It GETs `realm` with `service`, the scope and Basic `username:password`, and returns `token` (or `access_token`). The scope is `repository:<name>:pull` when `path` is `/v2/<name>/manifests|blobs|tags/...` (the name may contain slashes); `/v2/` and any other path give no scope. Tokens are cached per (realm, service, scope) until `expires_in` minus 10 seconds (60 seconds without `expires_in`). A missing argument or a failing realm is an error naming the realm, never the credentials. Pass credentials with `secret(...)`:

```yaml
plugins:
  oci: {}
proxies:
  registry:
    url: https://registry.example.com
    prepare: |
      const t = oci.token({
        realm: "https://registry.example.com/oauth2/token",
        service: "registry.example.com",
        path: req.path,
        username: secret("env:REGISTRY_USER"),
        password: secret("op:ci/registry/password"),
      });
      req.headers["Authorization"] = "Bearer " + t;
```

The full setup, with `hosts.toml` in the sandbox, is in [OCI registries](integrations/oci.md).

## edge.yaml

```yaml
id: laptop
cp: { addr: "127.0.0.1:9090", token: "env:ORC_EDGE_TOKEN" }
root: ~/.orc
max_jobs: 4
git_url: "https://github.com/{repo}.git"
repos: [acme/api, acme/web]
agents:
  claude: { command: claude-agent-acp, args: [], env: {}, sandbox: { egress: { anthropic: {} } } }
sandbox:
  driver: host
  firecracker: { rootfs: ghcr.io/acme/orc-sandboxd:latest, vcpus: 2, memory_mib: 2048 }
```

| Key | Default | Meaning |
|---|---|---|
| `id` | required | Edge id; matches an `edges[].id` of the CP. |
| `cp.addr` | required (`orc edge`, `orc sandbox run`) | gRPC address of the CP. |
| `cp.token` | required (same) | An `env:` ref to this edge's token (the value of the CP's `edges[].token`). Other stores are an error: the edge has no stores. |
| `root` | `~/.orc` | Working directory: clones, worktrees, `sandboxes/`. |
| `max_jobs` | `4` | Jobs run at once. |
| `git_url` | `https://github.com/{repo}.git` | Clone URL template with `{repo}` as the workflow runs' sandboxes see it. A local path (`./remotes/{repo}.git`) only works with the `host` driver. |
| `git_identity` | `name: orc`, `email: orc@localhost` | Author and committer of every commit made in a workspace, as `git_identity: { name: ..., email: ... }`. When present, both fields are required. Written into the config of each repository's bare clone on every sync, so it does not depend on the host's or sandbox's gitconfig. `GIT_AUTHOR_*` / `GIT_COMMITTER_*` environment variables override it. See [GitHub](integrations/github.md#commit-identity). |
| `repos` | none | Repositories the edge serves (`org/name` or `org/*`). |
| `agents.<name>.command` | none | Agent command, speaking ACP; a bare name is looked up on `PATH`, a path is relative to the file. |
| `agents.<name>.args`, `.env` | none | Arguments and extra environment of the command. |
| `agents.<name>.sandbox.egress` | none | Mapping of proxy name to settings (for example `anthropic: {}`) the agent's jobs may reach; an agent without it gets no model proxy. The git host proxy and the tool server are always granted. |
| `sandbox.driver` | `host` | `host` (a process of the edge's user, no isolation) or `firecracker` (a microVM). See [sandboxes](setup/sandboxes.md). |
| `sandbox.max_running` | `max_jobs` (also for 0) | Sandboxes awake at once (`firecracker` driver). A job that needs a sleeping sandbox waits in a FIFO queue until one sleeps or its workflow run is released. |
| `sandbox.sleep_after` | `5m` | How long a sandbox stays awake after its last job; then it sleeps and keeps its workspace. A job of its workflow run wakes it. |
| `sandbox.sleep_mode` | `stop` | `stop` or `hibernate` (`firecracker` driver; the host driver warns when it is set). `stop` stops the VM and keeps the disk, so processes are lost. `hibernate` also keeps a memory snapshot, so processes survive the sleep; the snapshot takes the VM's memory in disk space and is deleted on wake. |
| `sandbox.min_free_disk` | smaller of a tenth of the partition and `5GiB` | Free disk space (a size such as `5GiB`) that creating a VM, waking one and writing a hibernate snapshot must leave (`firecracker` driver; the host driver warns when it is set). A creation or wake that would leave less is declined: its job stays queued and retries every 30s, and the job shows the reason. A hibernate that would leave less is a stop instead. A stop is never declined. |
| `sandbox.proxies` | none | The CP proxies a sandbox may call, each `{name, env, port, token}`: `token` (optional) is `none` to let the proxy's gateway accept requests without a token (`firecracker` driver only; other values are errors): such a request is attributed to the sandbox's only current grant, to an access without job and push rights when there are several grants, and gets 401 when there is none; the `Authorization` and `X-Api-Key` headers are still stripped. Without it the gateway requires a granted token. `port` (optional, `firecracker` driver only) fixes the port the proxy listens on inside the sandbox, between 1024 and 65535 and unique among the entries, so a file written into the sandbox (a `hosts.toml`) can name it; entries without one get automatic ports that skip the fixed ones. `env` is the body of a JavaScript function that runs at every grant with `url` (the gateway's address in the sandbox) and `token`, and returns a map of environment variables for the sandbox's commands. The same name twice, or a variable set by two entries, is an error; so is a script error or timeout (naming the proxy). It is the only source of a sandbox's variables. |
| `plugins.<name>.*` | none | Config of the edge side of a plugin. `plugins.github: {}`: offers the [`github.ci-logs`](capabilities/github.ci-logs.md) capability, which reads through the proxy `github-actions` of the github plugin on the CP. `plugins.jira: {}`: offers the [`jira.read`](capabilities/jira.read.md) and [`jira.write`](capabilities/jira.write.md) capabilities, which read through the proxy `jira` that the Jira plugin provides on the CP. |
| `sandbox.firecracker.rootfs` | `ghcr.io/glothriel/orc/sandbox-rootfs:<version>` (`local:sandbox-rootfs` in a dev build) | Root filesystem artifact (the `sandbox` image as ext4); `local:<name>` names a cache entry. Build your own: [sandboxes](setup/sandboxes.md). |
| `sandbox.firecracker.images` | none | Extra [images](setup/sandboxes.md#images) a workflow may pick with `sandbox.image`: a map of name to artifact reference (as `rootfs`). A name matches `^[a-z0-9][a-z0-9-]{0,30}$`; `default` is reserved for `rootfs`. All are resolved at start. The edge registers `default` and these names. The host driver warns when it is set and ignores images. |
| `sandbox.firecracker.boot` | `ghcr.io/glothriel/orc/sandbox-boot:<version>` (`local:sandbox-boot`) | Kernel and initrd artifact. |
| `sandbox.firecracker.runner` | `ghcr.io/glothriel/orc/sandbox-runner:<version>` (`orc-sandbox-runner`) | Runner docker image. |
| `sandbox.firecracker.cache` | `~/.orc/artifacts` | Where pulled artifacts are stored (by digest). `orc sandbox pull` fills it. Registry credentials come from the docker config. |
| `sandbox.firecracker.vcpus`, `memory_mib` | `2` and `2048` | vCPUs and memory of the microVM. |

## Ref keys

Every key that takes a [ref](#secret-refs). "Side" is the process that resolves it.

| Config key | Side | Purpose |
|---|---|---|
| `auth.password` | CP | HTTP Basic password of the API and UI. Required unless `auth.proxy` is set. |
| `edges[].token` | CP | Bearer token of an edge; must equal the value the edge has. |
| `cp.token` | edge | The edge's token for connecting to the CP; `env:` only. |
| `--password` (CLI flag) | CLI | Password of the API for CLI commands; `env:` only, default `env:ORC_UI_PASSWORD`. |
| `plugins.github.token` | CP | GitHub personal access token (or use `plugins.github.app_id` and `plugins.github.private_key`; they exclude `token`). |
| `plugins.github.app_id`, `plugins.github.private_key` | CP | GitHub App ID and PEM private key; set together, instead of `token`. |
| `plugins.github.webhook_secret` | CP | HMAC secret of GitHub webhooks. |
| `plugins.jira.email` | CP | E-mail of the Jira account. |
| `plugins.jira.token` | CP | Jira API token. |
| `plugins.jira.webhook_token` | CP | Token in the Jira webhook URL. |
| `plugins.slack.bot_token` | CP | Slack bot token. |
| `plugins.slack.signing_secret` | CP | Signing secret of Slack webhooks. |
| `plugins.opconnect.token` | CP | 1Password Connect token; `env:` only. |
| `plugins.op.token` | CP | 1Password service account token; `env:` only; only with `-tags op`. |
| `plugins.opconnect.url` | CP | URL of the 1Password Connect server, default `http://127.0.0.1:8080`. |
| `plugins.bwserve.url` | CP | URL of `bw serve`, default `http://127.0.0.1:8087`. |
| `plugins.bwcli.password_file` | CP | Absolute path of the file with the Bitwarden master password, mode 0600. |
| `plugins.bwcli.client_id` | CP | Bitwarden API key client id; `env:` only. |
| `plugins.bwcli.client_secret` | CP | Bitwarden API key client secret; `env:` only. |
| `plugins.bwcli.server` | CP | Bitwarden server URL, for EU or Vaultwarden; optional. |
| `plugins.bwcli.binary` | CP | The `bw` binary, default `bw`. |
| `secret(ref)` in `proxies.<name>.prepare` | CP | Credential of an outside service (provider API keys, registry passwords). |

Only the CP holds GitHub, Jira, Slack and provider credentials; an edge holds only its own token. (Exception: `agents.*.env` with the `host` driver is plain configuration on the edge, see [models](integrations/models.md).)

## Troubleshooting

**`environment variable X is not set`**: an `env:` ref names a variable the process resolving it does not have. Export it in the shell or unit that starts `orc cp`/`orc edge`; the CP and the edge need different ones (table above). The error appears at the use that needs the value, not at start.

**A request answers 502 or a login fails naming a ref**: the store behind an `opconnect:`, `op:`, `bwserve:` or `bwcli:` ref is unreachable or the key does not exist. The cache keeps no stale value, so the failure shows once `cache_ttl` has passed; fix the store or the ref.

**`unknown field` or a YAML error at start**: a typo in a key; the message names the file and line. Keys are case sensitive.

**The edge does not connect / `unauthorized`**: the edge `id` is missing from `edges` on the CP, or the token differs. Check `cp.addr` reaches `listen.grpc` (a firewall, `127.0.0.1` vs `0.0.0.0`).

**The webhook does not reach orc**: in the GitHub (Settings, Webhooks, Recent deliveries) or Jira delivery log look at the status: no connection means the URL is not reachable from the internet (the CP's `listen.http` behind a proxy or tunnel); `404` means a wrong path (`/hooks/github`, `/hooks/jira/<token>`, `/hooks/slack`) or the section is not configured; `401` means a wrong secret/token or no `webhook_secret`/`webhook_token`; `202` means orc accepted it, so check `repos` (deliveries for other repositories are dropped) and the workflow's trigger. Meanwhile the poller still delivers events, up to `poll_interval` late.

**Orc reacts to its own comments**: `github.bot_login` or `jira.bot_account_id` is missing or wrong.

**A push is refused (`refused: ...` from the `github` proxy)**: the repository is not in `plugins.github.repos` (nor the workspace's own), the branch is not one the grant names, or the job's own access does not allow pushing that repository or branch (the workflow's `git.push` and `workspace` decide that). A push branch is `prefix/*`, never the default branch.

**A request answers 502 naming a proxy**: its `prepare` script threw, ran too long, read a `secret(...)` that is unset or whose store failed, or a function it called failed (for example `github.token()`). The message says which.

**The edge is rejected with `proxy X is not configured on the control plane`**: a name in the edge's `sandbox.proxies` is not in the CP's `proxies`, and not a proxy of a configured plugin (`plugins.jira` on the edge needs `plugins.jira` on the CP). `orc dev` and `orc validate --config orc.yaml --edge edge.yaml` find it before start.

**`/dev/kvm` missing or permission denied** (firecracker driver): the host has no KVM (a VM without nested virtualization, a container) or the edge's user is not in the `kvm` group; `ls -l /dev/kvm`. Use `driver: host` where KVM is unavailable. If the edge fails pulling the rootfs or boot artifact, run `orc sandbox pull --config edge.yaml` and check the registry credentials in the docker config; a dev build needs `images/firecracker/build.sh` first.

**A sandbox cannot reach a proxy**: the job's `sandbox.egress` does not name it (the 403 names the missing entry), the proxy is a hand-written one that is not in the edge's `sandbox.proxies`, or its `env` does not set the variables the client reads (an unknown proxy is an error when the edge connects). A model API answering 401 means the CP's key is wrong.

**`plugins.github.app_id needs plugins.github.repos`**: the installation is looked up through the first repository (or organization) of the list.

**Nothing starts for a pull request or issue**: the trigger's `match` does not hold, or the repository is not in `plugins.github.repos`; see [events](events.md). Run `orc validate <dir> --config orc.yaml` to check workflows.
