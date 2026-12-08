# Configuration

Two files configure orc: `orc.yaml` for the control plane (CP) and `edge.yaml` for an edge. `orc dev` reads both (`--config`, `--edge`); `orc cp` reads `orc.yaml`, `orc edge` and `orc sandbox run` read `edge.yaml`. See [setup](setup/dev.md) for how they are run.

Rules for both files:

- Unknown keys are errors (the message shows the line).
- Relative paths are relative to the config file; `~/` is the home directory.
- Secrets are never written in the file: a `*_env` key names an environment variable that must be set in the process that reads the file, or the process refuses to start (`environment variable X is not set`). The table [below](#environment-variables) lists them all.
- Durations are Go durations (`30s`, `5m`) and must be positive.
- Repository lists take `org/name` or `org/*`.

## orc.yaml

```yaml
listen: { http: "127.0.0.1:8080", grpc: "127.0.0.1:9090" }
data_dir: data
workflows_dir: workflows
manifests_dir: manifests
auth: { username: admin, password_env: ORC_UI_PASSWORD }
edges:
  - { id: laptop, token_env: ORC_EDGE_TOKEN }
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
| `auth.username` | none | HTTP Basic user for the API and UI. |
| `auth.password_env` | required unless `auth.proxy` is set | Variable with the password. Without it, Basic is off. |
| `auth.proxy` | none | Trust an authenticating proxy: `email_header` (e.g. `X-Forwarded-Email`), `groups_header`, `emails`, `groups`. A request carrying the email header is allowed when its email or a group is listed; both lists empty allows any email. orc trusts these headers, so run it only behind the proxy and pass `/hooks/` through unauthenticated (webhooks carry their own secrets). |
| `edges[].id`, `edges[].token_env` | none | One entry per edge that may connect (`orc cp`): its id and the variable with its bearer token. Both required. |
| `plugins.jira.*` | section absent | See [Jira](integrations/jira.md): `base_url`, `email_env`, `token_env`, `bot_account_id`, `webhook_token_env`, `jql`, `poll_interval`, `projects`. |
| `plugins.slack.*` | section absent | See [Slack](integrations/slack.md) and [plugins](plugins.md): `api_url`, `bot_token_env`, `signing_secret_env`, `channels`, `users`. |
| `proxies.<name>.*` | none | Outside services edges reach through the CP: `url` and `prepare`; below. |
| `dbos.poll_interval` | `1s` | How often DBOS looks for messages written by another process. |

`/healthz` answers `ok` without authentication.

### proxies

`proxies` maps a name to an outside service an edge's sandbox may reach through the CP; an edge's `sandbox.proxies` lists the names it uses. Each proxy has an absolute `url` and a `prepare` script: the body of a JavaScript function that runs on every request, sets the credentials and may refuse it.

```yaml
proxies:
  anthropic:
    url: https://api.anthropic.com
    prepare: |
      req.headers["x-api-key"] = secret("ANTHROPIC_API_KEY");
  git:
    url: https://github.com
    prepare: |
      // the push policy: see examples/sandbox/orc.yaml
      req.headers["Authorization"] = "Basic " + btoa("x-access-token:" + github.token());
  github-actions:
    url: https://api.github.com
    prepare: |
      if (req.method !== "GET" || !/^\/repos\/acme\/api\/actions\/(runs\/[0-9]+\/jobs|jobs\/[0-9]+\/logs)$/.test(req.path)) refuse(req.method + " " + req.path);
      req.headers["Authorization"] = "Bearer " + github.token();
```

| Key | Meaning |
|---|---|
| `url` | Absolute URL, required. The request goes there: its path prefix first, then `req.path`. The sandbox's credential headers are removed before `prepare` runs. |
| `prepare` | Required; compiled at start and by `orc validate --config`, so a syntax error fails there. |

What `prepare` sees:

| Name | Meaning |
|---|---|
| `req` | The request: `method`, `path`, `query` (a map; a request that repeats a query parameter is refused), `headers` (a map whose keys are case-insensitive: read, set and delete a header in any spelling). `path` and `headers` can be set; the body is not visible and passes untouched. |
| `access` | What the job's grant allows: `job` and `push`, a list of `{repo, branch}` the job may push to. Agents and chats have an empty list (read only). |
| `secret(name)` | The value of the CP's environment variable `name`; an unset variable is an error. A script has no other access to the environment. |
| `refuse(msg)` | Ends the request with 403 and the message. |
| `git.pushRefs(req)` | The refs a git push (`git-receive-pack`) updates, read from the start of the body while it stays a stream. A compressed or malformed body, or more than 1000 ref updates, is refused. |
| `github.token()` | A function of a plugin (`<plugin>.<function>`): the App installation token or the personal access token of `plugins.github`. Plugins contribute these functions, see [plugins](plugins.md). |
| `btoa(s)` | Base64 of a string. `eval`, `Function`, `new Date()` with no argument, `Date.now` and `Math.random` throw; scripts run in strict mode. |

A script that throws, runs longer than 2 seconds of its own JavaScript, or calls a function that fails or takes over 30 seconds answers 502 naming the proxy; `refuse` answers 403. A proxy runs one request's script at a time. Provider keys: [models](integrations/models.md).

## edge.yaml

```yaml
id: laptop
cp: { addr: "127.0.0.1:9090", token_env: ORC_EDGE_TOKEN }
root: ~/.orc
max_jobs: 4
git_url: "https://github.com/{repo}.git"
repos: [acme/api, acme/web]
agents:
  claude: { command: claude-agent-acp, args: [], env: {} }
sandbox:
  driver: host
  proxies:
    - name: anthropic
      env: |
        return { ANTHROPIC_BASE_URL: url, ANTHROPIC_API_KEY: token };
  firecracker: { rootfs: ghcr.io/acme/orc-sandboxd:latest, vcpus: 2, memory_mib: 2048 }
```

| Key | Default | Meaning |
|---|---|---|
| `id` | required | Edge id; matches an `edges[].id` of the CP. |
| `cp.addr` | required (`orc edge`, `orc sandbox run`) | gRPC address of the CP. |
| `cp.token_env` | required (same) | Variable with this edge's token (the CP's `edges[].token_env` value). |
| `root` | `~/.orc` | Working directory: clones, worktrees, `sandboxes/`. |
| `max_jobs` | `4` | Jobs run at once. |
| `git_url` | `https://github.com/{repo}.git` | Clone URL template with `{repo}` as the workflow runs' sandboxes see it. A local path (`./remotes/{repo}.git`) only works with the `host` driver. |
| `git_identity` | `name: orc`, `email: orc@localhost` | Author and committer of every commit made in a workspace, as `git_identity: { name: ..., email: ... }`. When present, both fields are required. Written into the config of each repository's bare clone on every sync, so it does not depend on the host's or sandbox's gitconfig. `GIT_AUTHOR_*` / `GIT_COMMITTER_*` environment variables override it. See [GitHub](integrations/github.md#commit-identity). |
| `repos` | none | Repositories the edge serves (`org/name` or `org/*`). |
| `agents.<name>.command` | none | Agent command, speaking ACP; a bare name is looked up on `PATH`, a path is relative to the file. |
| `agents.<name>.args`, `.env` | none | Arguments and extra environment of the command. |
| `sandbox.driver` | `host` | `host` (a process of the edge's user, no isolation) or `firecracker` (a microVM). See [sandboxes](setup/sandboxes.md). |
| `sandbox.max_running` | `max_jobs` (also for 0) | Sandboxes awake at once (`firecracker` driver). A job that needs a sleeping sandbox waits in a FIFO queue until one sleeps or its workflow run is released. |
| `sandbox.sleep_after` | `5m` | How long a sandbox stays awake after its last job; then it sleeps and keeps its workspace. A job of its workflow run wakes it. |
| `sandbox.sleep_mode` | `stop` | `stop` or `hibernate` (`firecracker` driver; the host driver warns when it is set). `stop` stops the VM and keeps the disk, so processes are lost. `hibernate` also keeps a memory snapshot, so processes survive the sleep; the snapshot takes the VM's memory in disk space and is deleted on wake. |
| `sandbox.min_free_disk` | smaller of a tenth of the partition and `5GiB` | Free disk space (a size such as `5GiB`) that creating a VM, waking one and writing a hibernate snapshot must leave (`firecracker` driver; the host driver warns when it is set). A creation or wake that would leave less is declined: its job stays queued and retries every 30s, and the job shows the reason. A hibernate that would leave less is a stop instead. A stop is never declined. |
| `sandbox.proxies` | none | The CP proxies a sandbox may call, each `{name, env}`: `env` is the body of a JavaScript function that runs at every grant with `url` (the gateway's address in the sandbox) and `token`, and returns a map of environment variables for the sandbox's commands. The same name twice, or a variable set by two entries, is an error; so is a script error or timeout (naming the proxy). It is the only source of a sandbox's variables. |
| `plugins.<name>.*` | none | Config of the edge side of a plugin. `plugins.github.ci_logs_proxy`: the CP proxy the [`github.ci-logs`](capabilities/github.ci-logs.md) capability reads; without it the capability is not offered. |
| `sandbox.firecracker.rootfs` | `ghcr.io/glothriel/orc/sandbox-rootfs:<version>` (`local:sandbox-rootfs` in a dev build) | Root filesystem artifact (the `sandbox` image as ext4); `local:<name>` names a cache entry. Build your own: [sandboxes](setup/sandboxes.md). |
| `sandbox.firecracker.boot` | `ghcr.io/glothriel/orc/sandbox-boot:<version>` (`local:sandbox-boot`) | Kernel and initrd artifact. |
| `sandbox.firecracker.runner` | `ghcr.io/glothriel/orc/sandbox-runner:<version>` (`orc-sandbox-runner`) | Runner docker image. |
| `sandbox.firecracker.cache` | `~/.orc/artifacts` | Where pulled artifacts are stored (by digest). `orc sandbox pull` fills it. Registry credentials come from the docker config. |
| `sandbox.firecracker.vcpus`, `memory_mib` | `2` and `2048` | vCPUs and memory of the microVM. |

## Environment variables

Every variable a config names. "Side" is the process that reads it, so where it must be exported.

| Config key | Side | Purpose |
|---|---|---|
| `auth.password_env` | CP | HTTP Basic password of the API and UI. Required unless `auth.proxy` is set. |
| `edges[].token_env` | CP | Bearer token of an edge; must equal the value the edge has. |
| `cp.token_env` | edge | The edge's token for connecting to the CP. |
| `plugins.github.token_env` | CP | GitHub personal access token (or use `plugins.github.app_id_env` and `plugins.github.private_key_env`; they exclude `token_env`). |
| `plugins.github.app_id_env`, `plugins.github.private_key_env` | CP | GitHub App ID and PEM private key, each in its own variable; set together, instead of `token_env`. |
| `plugins.github.webhook_secret_env` | CP | HMAC secret of GitHub webhooks. |
| `plugins.jira.email_env` | CP | E-mail of the Jira account. |
| `plugins.jira.token_env` | CP | Jira API token. |
| `plugins.jira.webhook_token_env` | CP | Token in the Jira webhook URL. |
| `plugins.slack.bot_token_env` | CP | Slack bot token. |
| `plugins.slack.signing_secret_env` | CP | Signing secret of Slack webhooks. |
| `secret("NAME")` in `proxies.<name>.prepare` | CP | Credential of an outside service (provider API keys). |

Only the CP holds GitHub, Jira, Slack and provider credentials; an edge holds only its own token. (Exception: `agents.*.env` with the `host` driver is plain configuration on the edge, see [models](integrations/models.md).)

## Troubleshooting

**`environment variable X is not set`**: the process reading the config does not have it. Export it in the shell or unit that starts `orc cp`/`orc edge`; the CP and the edge need different ones (table above).

**`unknown field` or a YAML error at start**: a typo in a key; the message names the file and line. Keys are case sensitive.

**The edge does not connect / `unauthorized`**: the edge `id` is missing from `edges` on the CP, or the token differs. Check `cp.addr` reaches `listen.grpc` (a firewall, `127.0.0.1` vs `0.0.0.0`).

**The webhook does not reach orc**: in the GitHub (Settings, Webhooks, Recent deliveries) or Jira delivery log look at the status: no connection means the URL is not reachable from the internet (the CP's `listen.http` behind a proxy or tunnel); `404` means a wrong path (`/hooks/github`, `/hooks/jira/<token>`, `/hooks/slack`) or the section is not configured; `401` means a wrong secret/token or no `webhook_secret_env`/`webhook_token_env`; `202` means orc accepted it, so check `repos` (deliveries for other repositories are dropped) and the workflow's trigger. Meanwhile the poller still delivers events, up to `poll_interval` late.

**Orc reacts to its own comments**: `github.bot_login` or `jira.bot_account_id` is missing or wrong.

**A push is refused (`refused: ...` from the git proxy)**: the `prepare` script of the proxy refuses it: the branch is not among the branches the script allows, the repository is not in its list, or the job's own access does not allow pushing that repository or branch (the workflow's `git.push` and `workspace` decide that). A push branch is `prefix/*`, never the default branch.

**A request answers 502 naming a proxy**: its `prepare` script threw, ran too long, read an unset `secret(...)`, or a function it called failed (for example `github.token()`). The message says which.

**The edge is rejected with `proxy X is not configured on the control plane`**: a name in the edge's `sandbox.proxies` (or `plugins.github.ci_logs_proxy`) is not in the CP's `proxies`. `orc dev` and `orc validate --config orc.yaml --edge edge.yaml` find it before start.

**`/dev/kvm` missing or permission denied** (firecracker driver): the host has no KVM (a VM without nested virtualization, a container) or the edge's user is not in the `kvm` group; `ls -l /dev/kvm`. Use `driver: host` where KVM is unavailable. If the edge fails pulling the rootfs or boot artifact, run `orc sandbox pull --config edge.yaml` and check the registry credentials in the docker config; a dev build needs `images/firecracker/build.sh` first.

**A sandbox cannot reach a proxy**: the proxy is not in the edge's `sandbox.proxies`, or its `env` does not set the variables the client reads (an unknown proxy is an error when the edge connects). A model API answering 401 means the CP's key is wrong.

**`plugins.github.app_id_env needs plugins.github.repos`**: the installation is looked up through the first repository (or organization) of the list.

**Nothing starts for a pull request or issue**: the trigger's `match` does not hold, or the repository is not in `plugins.github.repos`; see [events](events.md). Run `orc validate <dir> --config orc.yaml` to check workflows.
