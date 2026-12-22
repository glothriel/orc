# Configuration

Two files configure orc: `orc.yaml` for the control plane (CP) and `worker.yaml` for a worker. `orc dev` reads both (`--config`, `--worker`); `orc cp` reads `orc.yaml`, `orc worker` and `orc sandbox run` read `worker.yaml`. See [setup](setup/dev.md) for how they are run.

Rules for both files:

- Unknown keys are errors (the message shows the line).
- Relative paths are relative to the config file; `~/` is the home directory.
- Secrets are never written in the file: a ref key holds a [ref](#secret-refs) (`env:NAME`, `opconnect:...`, `op:...`, `bwserve:...`, `bwcli:...`) that names where the value is. Refs are resolved when used, never at start; the table [below](#ref-keys) lists every ref key.
- Durations are Go durations (`30s`, `5m`) and must be positive.
- Repository lists take `org/name` or `org/*`.

## Secret refs

A ref is `<store>:<key>`, split at the first colon: `env:NAME` reads an environment variable, the other stores (`opconnect`, `op`, `bwserve`, `bwcli`) are secret stores ([opconnect](reference/plugins/opconnect.md), [op](reference/plugins/op.md), [bwserve](reference/plugins/bwserve.md), [bwcli](reference/plugins/bwcli.md)) that plugins contribute. A ref is resolved lazily, at the use that needs it, and cached per store; the rules, the cache, the validation and the bootstrap of store credentials are on the page of [the core](reference/core.md#secret-refs).

## orc.yaml

Every key, with its type, default and meaning, is in the generated [`orc.yaml` reference](reference/config/orc.md); the sections of plugins are on their [plugin pages](reference/plugins/README.md) and in [integrations](plugins.md). `/healthz` answers `ok` without authentication.

### plugins_dir

`plugins_dir` is the directory of the [script plugins](plugins.md#script-plugins), relative to the config file (`~/` is allowed); it defaults to `plugins`. A missing directory means none. `<name>.js` is the control plane file of a plugin and `<name>.worker.js` its worker file, which the control plane sends to the workers. The directory is read once at start. A script plugin takes its config from `plugins.<name>` like a bundled one.

### proxies

`proxies` maps a name to an outside service a worker's sandbox may reach through the CP; a worker's `sandbox.proxies` lists the names it uses. Each proxy has an absolute `url` and a `prepare` script: the body of a JavaScript function that runs on every request, sets the credentials and may refuse it.

A plugin can provide a proxy under its own name: `anthropic` and `openai` (the model providers), `github` and `github/actions`, `jira` and `oci/<registry>`. A plugin's proxy is named `<plugin>` or `<plugin>/<key>`; a hand-written proxy cannot take a plugin's name, and a key under `proxies` cannot contain `/`: both are config errors on the CP (`orc validate --config` too), and a name the CP lacks is one on the worker. A job reaches a proxy only through [`sandbox.access`](workflows.md#sandbox-access); a name that is neither a plugin's proxy nor in `proxies` fails `orc validate` and start. The jira plugin provides `jira`, which adds the Jira credentials and allows only the requests the `jira.read` and `jira.write` tools use. Listing it in a worker's `sandbox.proxies` exposes those requests, `PUT` on every issue included, to the sandbox without the tools' rules; see [Jira](reference/plugins/jira.md#4-agents-tools-and-the-proxy).

```yaml
proxies:
  mistral:
    url: https://api.mistral.ai
    prepare: |
      // grant.access holds this proxy's sandbox.access settings
      req.headers["Authorization"] = "Bearer " + secret("env:MISTRAL_API_KEY");
  repo-mirror:
    url: https://github.com
    prepare: |
      if (!grant.repos.includes("acme/api")) refuse("not for this workspace");
      req.headers["Authorization"] = "Basic " + btoa("x-access-token:" + github.token());
```

The keys `url` and `prepare` are in the [`orc.yaml` reference](reference/config/orc.md). `url` is where the request goes: its path prefix first, then `req.path`.

What `prepare` sees, in `orc.yaml` as globals and in a [script plugin](plugins.md#the-argument-object-of-prepare) in the argument object:

| Name | Meaning |
|---|---|
| `req` | The request: `method`, `path`, `query` (a map; a request that repeats a query parameter is refused), `headers` (a map whose keys are case-insensitive: read, set and delete a header in any spelling). `path` and `headers` can be set; the body is not visible and passes untouched. |
| `grant` | What the job's grant allows: `job`; `push`, a list of `{repo, branch}` the job may push to (agents and chats have an empty list, read only; only branch entries are listed, a tag the job may push is not, and the `github` proxy checks it itself); `repos`, the workspace's repositories (`owner/name`); and `access`, the `sandbox.access` settings of this proxy only, keyed by its full name (a script plugin's proxy: the full name, or the plugin's name alone for the key equal to it). The CP does not enforce the grant of other gateways; the worker's gateway does. |
| `secret(ref)` | The value of a [ref](#secret-refs): `secret("env:ANTHROPIC_API_KEY")`, `secret("op:vault/item/field")`. A bare name, an unknown store or a failing store is an error. A script has no other access to the environment. |
| `refuse(msg)` | Ends the request with 403 and the message. |
| `git.pushRefs(req)` | The refs a git push (`git-receive-pack`) updates, read from the start of the body while it stays a stream. A compressed or malformed body, or more than 1000 ref updates, is refused. |
| `github.token()` | A function of a plugin (`<plugin>.<function>`): the App installation token or the personal access token of `plugins.github`. Plugins contribute these functions, see [plugins](plugins.md). |
| `oci.token(args)` | A function of the `oci` plugin: a registry bearer token, see [below](#oci-registries-through-a-proxy). |
| `btoa(s)` | Base64 of a string. `eval`, `Function`, `new Date()` with no argument, `Date.now` and `Math.random` throw; scripts run in strict mode. |

A script that throws, runs longer than 2 seconds of its own JavaScript, or calls a function that fails or takes over 30 seconds answers 502 naming the proxy; `refuse` answers 403. A proxy runs one request's script at a time. Provider keys: [anthropic](reference/plugins/anthropic.md), [openai](reference/plugins/openai.md).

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

The full setup, with `hosts.toml` in the sandbox, is in [OCI registries](reference/plugins/oci.md).

## worker.yaml

Every key, with its type, default and meaning, is in the generated [`worker.yaml` reference](reference/config/worker.md). The `sandbox` keys are explained in [sandboxes](setup/sandboxes.md); `sandbox.plugin_setup_timeout` bounds the [plugin setup](plugins.md#plugin-setup) commands of one plugin at each grant (default `2m`); `plugins.<name>` on the worker turns on the worker side of a plugin: `plugins.github: {}` offers the [`github.workflow-run-logs`](reference/tools/github.workflow-run-logs.md) tool, which reads through the proxy `github/actions` of the github plugin on the CP, and `plugins.jira: {}` offers [`jira.read`](reference/tools/jira.read.md) and [`jira.write`](reference/tools/jira.write.md), which read through the proxy `jira` that the Jira plugin provides on the CP. A name under `plugins:` that is not bundled is a [script plugin](plugins.md#script-plugins): the worker gets its file from the control plane, and `orc validate --worker` checks its keys when the plugin has a worker file in `plugins_dir`.

## Ref keys

Every key that takes a [ref](#secret-refs). "Side" is the process that resolves it.

| Config key | Side | Purpose |
|---|---|---|
| `auth.password` | CP | HTTP Basic password of the API and UI. Required unless `auth.proxy` is set. |
| `workers[].token` | CP | Bearer token of a worker; must equal the value the worker has. |
| `cp.token` | worker | The worker's token for connecting to the CP; `env:` only. |
| `--password` (CLI flag) | CLI | Password of the API for CLI commands; `env:` only, default `env:ORC_UI_PASSWORD`. |
| `plugins.<name>.*` | CP | The ref keys of a plugin are in its [config page](reference/config/README.md). |
| `secret(ref)` in `proxies.<name>.prepare` | CP | Credential of an outside service (provider API keys, registry passwords). |

Only the CP holds GitHub, Jira, Slack, Discord and provider credentials; a worker holds only its own token. (Exception: `agents.*.env` with the `host` driver is plain configuration on the worker, see [anthropic](reference/plugins/anthropic.md), [openai](reference/plugins/openai.md).)

## Troubleshooting

**`environment variable X is not set`**: an `env:` ref names a variable the process resolving it does not have. Export it in the shell or unit that starts `orc cp`/`orc worker`; the CP and the worker need different ones (table above). The error appears at the use that needs the value, not at start.

**A request answers 502 or a login fails naming a ref**: the store behind an `opconnect:`, `op:`, `bwserve:` or `bwcli:` ref is unreachable or the key does not exist. The cache keeps no stale value, so the failure shows once `cache_ttl` has passed; fix the store or the ref.

**`unknown field` or a YAML error at start**: a typo in a key; the message names the file and line. Keys are case sensitive.

**The worker does not connect / `unauthorized`**: the worker `id` is missing from `workers` on the CP, or the token differs. Check `cp.addr` reaches `listen.grpc` (a firewall, `127.0.0.1` vs `0.0.0.0`).

**The webhook does not reach orc**: in the GitHub (Settings, Webhooks, Recent deliveries) or Jira delivery log look at the status: no connection means the URL is not reachable from the internet (the CP's `listen.http` behind a proxy or tunnel); `404` means a wrong path (`/hooks/github`, `/hooks/jira/<token>`, `/hooks/slack`, `/hooks/webhook/<name>`) or the section is not configured; `401` means a wrong secret/token or no `webhook_secret`/`webhook_token`; `202` means orc accepted it, so check `repos` (deliveries for other repositories are dropped) and the workflow's trigger. Meanwhile the poller still delivers events, up to `poll_interval` late.

**Jira finds nothing or the poll log says `poll failed`**: the credentials do not authenticate, or a scope is missing; the error names it. See [Jira failures](reference/plugins/jira.md#failures).

**Orc reacts to its own comments**: `github.bot_login` or `jira.bot_account_id` is missing or wrong.

**A push is refused (`refused: ...` from the `github` proxy)**: the repository is not in `plugins.github.repos` (nor the workspace's own), the branch is not one the grant names, or the job's own access does not allow pushing that repository or branch (the workflow's `git.push` and `workspace` decide that). A push branch is `prefix/*`, never the default branch.

**A request answers 502 naming a proxy**: its `prepare` script threw, ran too long, read a `secret(...)` that is unset or whose store failed, or a function it called failed (for example `github.token()`). The message says which.

**The worker is rejected with `proxy X is not configured on the control plane`**: a name in the worker's `sandbox.proxies` is not in the CP's `proxies`, and not a proxy of a configured plugin (`plugins.jira` on the worker needs `plugins.jira` on the CP). `orc dev` and `orc validate --config orc.yaml --worker worker.yaml` find it before start.

**`/dev/kvm` missing or permission denied** (firecracker driver): the host has no KVM (a VM without nested virtualization, a container) or the worker's user is not in the `kvm` group; `ls -l /dev/kvm`. Use `driver: host` where KVM is unavailable. If the worker fails pulling the rootfs or boot artifact, run `orc sandbox pull --config worker.yaml` and check the registry credentials in the docker config; a dev build needs `images/firecracker/build.sh` first.

**A sandbox cannot reach a proxy**: the job's `sandbox.access` does not name it (the 403 names the missing entry), the proxy is a hand-written one that is not in the worker's `sandbox.proxies`, or its `env` does not set the variables the client reads (an unknown proxy is an error when the worker connects). A model API answering 401 means the CP's key is wrong.

**`plugins.github.app_id needs plugins.github.repos`**: the installation is looked up through the first repository (or organization) of the list.

**Nothing starts for a pull request or issue**: the trigger's `match` does not hold, or the repository is not in `plugins.github.repos`; see [events](reference/events/README.md). Run `orc validate <dir> --config orc.yaml` to check workflows.
