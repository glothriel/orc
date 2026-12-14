# Setup: `orc dev`

`orc dev` runs the control plane (CP) and one worker in one process, wired
in-process (no gRPC between them). It is the laptop and evaluation setup; the
first run is in [`../quickstart.md`](../quickstart.md).

## What runs where

One process, `orc dev --config orc.yaml --worker worker.yaml`:

| Part | Does | Config |
|---|---|---|
| CP | interprets workflows durably (SQLite in `data_dir`), HTTP API, UI, webhooks `/hooks/`, `/healthz`, pollers | `orc.yaml` |
| worker | git worktrees under `root`, checks, agents (the agent process), sandboxes | `worker.yaml` |

- Ports: `listen.http` of `orc.yaml` (UI, API, webhooks). `listen.grpc` and
  `workers:` are not used; `cp:` in `worker.yaml` is ignored.
- No worker token: the transport is in-process.
- The sandbox driver is `host` unless `worker.yaml` says otherwise: commands run
  as your user, with your environment and git credentials, so `git_url` can be
  an SSH URL, a local path or a `file://` URL. See [`sandboxes.md`](sandboxes.md).
- Start a workflow run from the command line with `--start <workflow>
  [--input k=v] [--exit]`, or later with `orc start` against the API.
- `make dev` runs the demo (fake GitHub, Jira and Slack, fake agent) with
  nothing external; see the README. The fake Slack is on
  http://127.0.0.1:8093: post a message mentioning `<@UORCBOT>` in `#demo`
  and the workflow `slack-demo` (`examples/slack-demo.yaml`) answers in the
  thread. See [`../reference/plugins/slack.md`](../reference/plugins/slack.md).

## Host requirements

- OS: Linux or macOS (the `firecracker` driver: Linux only).
- To build: Go (version in `go.mod`), Node 24 (the UI), `make`. A plain
  `go build ./cmd/orc` works but serves no UI. Not needed to run a built binary.
- `git` on `PATH`, with push access to the repositories as the user running orc.
- The agent on `PATH` (or a path in `worker.yaml`), for Claude
  `claude-agent-acp`, logged in or with its API key in `agents.<name>.env`.
- Disk: bare clones and one worktree per workflow run under `root` (default
  `~/.orc`); size them by your repositories.
- Root: not needed. Docker, the docker group, `/dev/kvm` and user namespaces:
  not needed with the `host` driver.
- Network: outbound HTTPS to `api.github.com` and the model API; inbound only
  if GitHub or Jira webhooks must reach `listen.http` (otherwise pollers catch
  events with a delay; see [the GitHub plugin](../reference/plugins/github.md)).
