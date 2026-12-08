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
jira: { ... }     # integrations/jira.md
plugins:
  github: { ... } # integrations/github.md, plugins.md
  slack: { ... }  # integrations/slack.md
egress: { ... }   # below
dbos: { poll_interval: 1s }
```

| Key | Default | Meaning |
|---|---|---|
| `listen.http` | none | Address of the HTTP API, the UI, `/hooks/` and `/healthz`. |
| `listen.grpc` | `:9090` | gRPC address edges connect to (`orc cp`; `orc dev` runs the edge in-process). |
| `data_dir` | `data` | SQLite database and DBOS state. |
| `workflows_dir` | required | Workflows, `lib/`, `projects.yaml` and central manifests. Usually a checkout of the config repository. |
| `manifests_dir` | `manifests` | Central [manifests](manifest.md), relative to `workflows_dir`, no `..`. |
| `auth.username` | none | HTTP Basic user for the API and UI. |
| `auth.password_env` | required unless `auth.proxy` is set | Variable with the password. Without it, Basic is off. |
| `auth.proxy` | none | Trust an authenticating proxy: `email_header` (e.g. `X-Forwarded-Email`), `groups_header`, `emails`, `groups`. A request carrying the email header is allowed when its email or a group is listed; both lists empty allows any email. orc trusts these headers, so run it only behind the proxy and pass `/hooks/` through unauthenticated (webhooks carry their own secrets). |
| `edges[].id`, `edges[].token_env` | none | One entry per edge that may connect (`orc cp`): its id and the variable with its bearer token. Both required. |
| `github.*` | section absent | See [GitHub](integrations/github.md): `api_url`, `token_env`, `app_id_env`, `private_key_env`, `bot_login`, `webhook_secret_env`, `repos`, `poll_interval`. |
| `jira.*` | section absent | See [Jira](integrations/jira.md): `base_url`, `email_env`, `token_env`, `bot_account_id`, `webhook_token_env`, `jql`, `poll_interval`. |
| `plugins.slack.*` | section absent | See [Slack](integrations/slack.md) and [plugins](plugins.md): `api_url`, `bot_token_env`, `signing_secret_env`, `channels`, `users`. |
| `egress.<service>.*` | none | Outside services edges reach through the CP; below. |
| `dbos.poll_interval` | `1s` | How often DBOS looks for messages written by another process. |

`/healthz` answers `ok` without authentication.

### egress

`egress` maps a service name to an upstream; an edge's sandbox may call the names in its `sandbox.services`. Three kinds:

```yaml
egress:
  anthropic:                       # kind http (default)
    url: https://api.anthropic.com
    header: x-api-key
    prefix: ""
    value_env: ANTHROPIC_API_KEY
    headers: { anthropic-version: "2023-06-01" }
  git:
    kind: git
    url: https://github.com        # default
    git_host: github               # default: the only plugin with a git host
    repos: [acme/api, acme/web]    # default: plugins.github.repos
    push_branches: ["orc/*"]
  github:actions:
    kind: github:actions
    url: https://api.github.com    # default
    repos: [acme/api, acme/web]    # default: plugins.github.repos
```

Kind `github:actions` (of the github plugin) lets an edge read the job list of a GitHub workflow run (`GET /repos/{owner}/{name}/actions/runs/{id}/jobs`) and the logs of a job (`GET /repos/{owner}/{name}/actions/jobs/{id}/logs`) with the token of `plugins.github`, and nothing else. The logs endpoint's redirect is passed on unfollowed.

| Key | Kind | Meaning |
|---|---|---|
| `kind` | all | `http` (default), `git` or a kind of a plugin (`github:actions`). |
| `url` | all | Absolute URL. Required for `http`; `git` defaults to the clone URL of its git host (`https://github.com`), `github:actions` to `https://api.github.com`. |
| `header`, `value_env` | http | Credential header and the variable holding its value. Required. |
| `prefix` | http | Put before the value, e.g. `"Bearer "`. |
| `headers` | http | Extra headers on every request. |
| `git_host` | git | The plugin whose git host and token the entry uses. Defaults to the only plugin with a git host; with none or several it is a config error naming the choices. |
| `repos` | git, github:actions | Repositories the service may reach; defaults to the repos of the git host (`plugins.github.repos`). One of them is required. |
| `push_branches` | git | The only branches a push may update: names or `prefix/*`. Empty means git is read only. Keep default branches out of it. |

A `git` entry takes its credential from a git host (a plugin that has one, `plugins.github`), and it must not set `header`, `prefix`, `value_env` or `headers`; an `http` entry must not set `repos` or `push_branches`. Provider keys: [models](integrations/models.md).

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
  services: [anthropic, git]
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
| `sandbox.services` | none | `egress` service names a sandbox may call. |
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
| `github.app_id_env`, `github.private_key_env` | CP | GitHub App ID and PEM private key, each in its own variable; set together, instead of `token_env`. |
| `github.webhook_secret_env` | CP | HMAC secret of GitHub webhooks. |
| `jira.email_env` | CP | E-mail of the Jira account. |
| `jira.token_env` | CP | Jira API token. |
| `jira.webhook_token_env` | CP | Token in the Jira webhook URL. |
| `plugins.slack.bot_token_env` | CP | Slack bot token. |
| `plugins.slack.signing_secret_env` | CP | Signing secret of Slack webhooks. |
| `egress.<name>.value_env` | CP | Credential of an outside service (provider API keys). |

Only the CP holds GitHub, Jira, Slack and provider credentials; an edge holds only its own token. (Exception: `agents.*.env` with the `host` driver is plain configuration on the edge, see [models](integrations/models.md).)

## Troubleshooting

**`environment variable X is not set`**: the process reading the config does not have it. Export it in the shell or unit that starts `orc cp`/`orc edge`; the CP and the edge need different ones (table above).

**`unknown field` or a YAML error at start**: a typo in a key; the message names the file and line. Keys are case sensitive.

**The edge does not connect / `unauthorized`**: the edge `id` is missing from `edges` on the CP, or the token differs. Check `cp.addr` reaches `listen.grpc` (a firewall, `127.0.0.1` vs `0.0.0.0`).

**The webhook does not reach orc**: in the GitHub (Settings, Webhooks, Recent deliveries) or Jira delivery log look at the status: no connection means the URL is not reachable from the internet (the CP's `listen.http` behind a proxy or tunnel); `404` means a wrong path (`/hooks/github`, `/hooks/jira/<token>`, `/hooks/slack`) or the section is not configured; `401` means a wrong secret/token or no `webhook_secret_env`/`webhook_token_env`; `202` means orc accepted it, so check `repos` (deliveries for other repositories are dropped) and the workflow's trigger. Meanwhile the poller still delivers events, up to `poll_interval` late.

**Orc reacts to its own comments**: `github.bot_login` or `jira.bot_account_id` is missing or wrong.

**A push is refused (`refused: ...` from the git egress)**: the branch is not in the `egress.git.push_branches` list, the list is empty (read only), or the job's own access does not allow pushing that repository or branch (the workflow's `git.push` and `workspace` decide that). Add `prefix/*` for the branches workflows push, never the default branch.

**A GitHub workflow run's jobs or logs are refused (`refused: ...` from the github:actions egress)**: the repository is not in `egress.github:actions.repos` (or `plugins.github.repos`), or the request is not a GET of a run's jobs or a job's logs.

**`git` fails with the repository not allowed**: the repository is not in `egress.git.repos` (or `plugins.github.repos`).

**`/dev/kvm` missing or permission denied** (firecracker driver): the host has no KVM (a VM without nested virtualization, a container) or the edge's user is not in the `kvm` group; `ls -l /dev/kvm`. Use `driver: host` where KVM is unavailable. If the edge fails pulling the rootfs or boot artifact, run `orc sandbox pull --config edge.yaml` and check the registry credentials in the docker config; a dev build needs `images/firecracker/build.sh` first.

**A sandbox cannot reach a service**: the service is not in the edge's `sandbox.services`, or not in the CP's `egress` (an unknown service is an error at start). A model API answering 401 means the CP's key is wrong.

**`plugins.github.app_id_env needs plugins.github.repos`**: the installation is looked up through the first repository (or organization) of the list.

**Nothing starts for a pull request or issue**: the trigger's `match` does not hold, or the repository is not in `plugins.github.repos`; see [events](events.md). Run `orc validate <dir> --config orc.yaml` to check workflows.
