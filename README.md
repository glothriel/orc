# orc

orc is a durable workflow orchestrator for coding agents. A single Go binary
runs workflows defined in YAML: a control plane (CP) interprets them durably
(DBOS on SQLite, so a restart resumes every instance where it stopped) and
sends steps to edges. Edges run git worktrees, checks and agents (Claude over
ACP). orc reacts to GitHub and Jira events (webhooks plus pollers) and shows
instances in a web UI with the graph, expanded `map` nodes and live agent
transcripts. From any agent run you can open a side chat with that agent
(a fork of its session, invisible to the workflow) and let it send agreed
feedback back to the workflow.

How it works (components, execution, edges, events, DSL): [`ARCHITECTURE.md`](ARCHITECTURE.md).

## Build

Requirements: Go (version in `go.mod`), Node 24 (the UI), `git`, and for
`make generate` [`buf`](https://buf.build) and
[`golangci-lint`](https://golangci-lint.run) v2 (on `PATH` or in `~/go/bin`).

```sh
make build             # web/ -> cmd/orc/dist, then bin/orc with the UI embedded
make test              # unit tests (no network, no external processes)
make test-integration  # SQLite, DBOS, gRPC, git, fakeagent, TestDemoWorkflow, TestParallelSameRepo
make lint              # golangci-lint (import rules in .golangci.yml) and eslint
make cover             # coverage thresholds per package
make generate          # mocks and protobuf code
```

A plain `go build ./cmd/orc` works too, but serves no UI.

## Try it: `make dev` (or `make demo`)

```sh
make dev
```

This runs the demo workflow (`examples/demo.yaml` and `examples/demo-task.yaml`)
in `orc dev` (CP and one edge in one process) with nothing external:

- `cmd/fakeservices` serves a fake GitHub (`127.0.0.1:8091`) and a fake Jira
  (`127.0.0.1:8092`) that send webhooks to orc, and plays the humans: it
  adds the label `agent` to issue `DEMO-1`, and merges a pull request once
  orc has posted its summary.
- `cmd/fakeagent` plays the agents, driven by `examples/dev/scenario.json`.
- `examples/dev/setup.sh` creates three local repositories (`demo/api`,
  `demo/web`, `demo/worker`) in `examples/.work/`.

Open <http://localhost:8080> (user `admin`, password `$ORC_UI_PASSWORD`, by
default `dev`). The run takes about 30 seconds: catalog, planner, plan
validation, then a `map` running `demo-task` for `api-T1` and, after it,
`web-T1` and `worker-T1` in parallel (sync, developer, a failing check fixed in
the developer's session, push, pull request, review with changes then approval,
comment, merge), then a Jira summary and a wait for a human merge. `Ctrl-C`
stops orc and the fakes (or `make stop` from another terminal); `make dev`
starts from scratch every time. `make clean` stops everything and removes build
outputs and the dev state (`bin/`, the embedded front, `examples/.work/`).

## Running it against real GitHub and Jira

orc ships only the demo; real workflows and their configs live outside this
repository (for example `../configs/wormhole`: a GitHub-issue-to-pull-request
flow on one repository). A deployment needs:

1. A definitions directory (workflow YAMLs, `prompts/`, `schemas/`, `lib/`,
   and `projects.yaml` when a workflow uses `repos.catalog`).
2. Optionally, a manifest `.orc/repo.yaml` on the default branch of a
   repository. Without it orc still reads and writes the repository, as if
   the manifest were empty; add one (or a field) only to change a default:

   ```yaml
   description: HTTP API of the shop  # default: the GitHub repository description
   base: develop                    # final pull requests go here; default: the default branch
   validate: ["go test ./..."]      # the gate after every developer turn; default: none (passes)
   setup: ["go mod download"]       # run once per new worktree; default: none
   rules: AGENTS.md                 # appended to every agent prompt; default: none
   interfaces: ["REST /api/v1"]     # what other repositories consume; default: none
   merge: rebase                    # github.merge method; default: squash
   ```

   A manifest that does not parse is an error. To leave no file in the
   repository, keep the manifest in the definitions directory instead, as
   `manifests/<org>/<repo>.yaml`; it replaces `.orc/repo.yaml`. See
   [docs/manifest.md](docs/manifest.md).

3. `orc.yaml` with `definitions_dir`, the `github` and/or `jira` sections and
   their webhooks (`/hooks/github`, `/hooks/jira/<token>`); pollers catch
   whatever webhooks miss.
4. `edge.yaml` with the same repositories, a `git_url` with push rights and
   the Claude runner.
5. `orc validate --config orc.yaml <definitions dir>`, then `orc dev` (or
   `orc cp` + `orc edge`).

## Commands

```sh
orc dev   --config orc.yaml --edge edge.yaml   # CP and an edge in one process
orc cp    --config orc.yaml                    # control plane, edges over gRPC
orc edge  --config edge.yaml                    # an edge
orc validate [--config orc.yaml] <file|dir>    # static validation of definitions
orc start <definition> --subject S --input k=v  # start an instance through the API
orc terminate <instance-id>                     # stop a running instance for good through the API
orc interrupt <instance-id>                     # stop it gracefully: its interrupted route runs
```

`orc dev` and `orc cp` also take `--start <definition> [--input k=v] [--exit]`
to start one instance without the API.

## Configuration

Secrets are always passed by environment variable name (`*_env`), never as
values. Relative paths are relative to the config file.

`orc.yaml` (control plane):

```yaml
listen: { http: ":8080", grpc: ":9090" }  # http: API, UI, /hooks/, /healthz
data_dir: ./data                          # orc.db, dbos.db
definitions_dir: ./examples               # *.yaml, prompts/, schemas/, lib/, projects.yaml
auth: { username: admin, password_env: ORC_UI_PASSWORD }  # HTTP Basic; optional with proxy:
  # proxy: { email_header: X-Forwarded-Email, groups_header: X-Forwarded-Groups, emails: [a@x.io], groups: [devs] }
edges:                                    # orc cp only
  - { id: laptop, token_env: ORC_EDGE_LAPTOP_TOKEN }
github:                                   # optional; enables github.* and repos.catalog
  api_url: https://api.github.com
  token_env: GITHUB_TOKEN                     # a personal access token, or:
  # app_dir: ./gh-app                         # GitHub App: config.json {"app_id"} + private-key.pem
  bot_login: my-bot                           # optional with app_dir (<slug>[bot])
  webhook_secret_env: GITHUB_WEBHOOK_SECRET   # POST /hooks/github
  repos: [org/api, org/web]                   # or "org/*": every repository of org
  poll_interval: 60s
jira:                                     # optional; enables jira.comment
  base_url: https://example.atlassian.net
  email_env: JIRA_EMAIL
  token_env: JIRA_TOKEN
  bot_account_id: "..."
  webhook_token_env: JIRA_WEBHOOK_TOKEN       # POST /hooks/jira/<token>
  jql: "project in (ABC)"
  poll_interval: 120s
```

With `auth.proxy`, requests carrying the email header are authenticated by
the proxy (allowed when the email or a group is listed; both lists empty
allows any email), and `password_env` becomes optional (Basic is off without
it). orc trusts these headers, so run it only behind the proxy, and pass
`/hooks/` through the proxy unauthenticated (webhooks carry their own secrets).

The GitHub webhook (JSON) sends the events `pull_request`,
`pull_request_review`, `pull_request_review_comment`, `issues`,
`issue_comment` and `workflow_run`. The token or GitHub App also needs read
access to Actions (`actions: read`) for the CI events `pr.ci_failed` and
`pr.ci_passed`.

`edge.yaml`:

```yaml
id: laptop
cp: { addr: "localhost:9090", token_env: ORC_EDGE_TOKEN }  # ignored by orc dev
root: ~/.orc                          # bare clones, worktrees, cached results
max_jobs: 4
git_url: "git@github.com:{repo}.git"   # or a local path / file:// URL
repos: [org/api, org/web]              # or "org/*"
runners:
  claude: { command: claude-agent-acp, args: [], env: {} }   # on PATH, or a path relative to edge.yaml
```

The workflow DSL is described in [`ARCHITECTURE.md`](ARCHITECTURE.md#2-workflows);
`examples/` holds the demo.

## Layout

```
cmd/orc          the binary (wiring, CLI, integration and e2e tests)
cmd/fakeagent     ACP agent driven by a scenario file (tests, make dev)
cmd/fakeservices  fake GitHub and Jira servers for make dev
internal/         core, dsl, expr, engine, nodes, events, cp, edge, agent,
                  durable, store, transport, integrations, sys
web/              the UI (React, Vite), embedded with make build
examples/         demo workflow and make dev configs (dev/)
```
