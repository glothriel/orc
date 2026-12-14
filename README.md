# orc

orc is a durable workflow orchestrator for coding agents. A single Go binary
runs workflows defined in YAML: a control plane (CP) interprets them durably
(DBOS on SQLite, so a restart resumes every workflow run where it stopped) and
sends jobs to workers. Workers run git worktrees, checks and agents (Claude over
ACP). orc reacts to GitHub, Jira, Slack and Discord events (webhooks, pollers and the Discord Gateway) and shows
workflow runs in a web UI with the graph, expanded `map` nodes and live agent
transcripts. Each `agent` node of a workflow run can have one side chat with its agent,
moved to the newest node run and listed in the workflow run view
(a fork of its session, invisible to the workflow) and let it send agreed
feedback back to the workflow.

Start with the [quick start](docs/quickstart.md); the index of the docs is [below](#documentation). How it works inside: [`ARCHITECTURE.md`](ARCHITECTURE.md).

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
in `orc dev` (CP and one worker in one process) with nothing external:

- `cmd/fakeservices` serves a fake GitHub (`127.0.0.1:8091`) and a fake Jira
  (`127.0.0.1:8092`) and a fake Slack (`127.0.0.1:8093`, ping `<@UORCBOT>` in `#demo`)
  that send webhooks to orc, and plays the humans: it
  adds the label `agent` to issue `DEMO-1`, and merges a pull request once
  orc has posted its summary.
- `cmd/fakeagent` plays the agents, driven by `examples/dev/scenario.json`.
- `examples/dev/setup.sh` creates three local repositories (`demo/api`,
  `demo/web`, `demo/worker`) in `examples/.work/`.

Open <http://localhost:8080> (user `admin`, password `$ORC_UI_PASSWORD`, by
default `dev`). The workflow run takes about 30 seconds: planner, plan
validation, then a `map` running `demo-task` for `api-T1` and, after it,
`web-T1` and `worker-T1` in parallel (sync, developer, a failing check fixed in
the developer's session, push, pull request, review with changes then approval,
comment, merge), then a Jira summary and a wait for a human merge. `Ctrl-C`
stops orc and the fakes (or `make stop` from another terminal); `make dev`
starts from scratch every time. `make clean` stops everything and removes build
outputs and the dev state (`bin/`, the embedded front, `examples/.work/`).

## Documentation

Also published at <https://glothriel.github.io/orc/> (built from `docs/` with
`make docs`, [mdBook](https://rust-lang.github.io/mdBook/); navigation in
[`docs/SUMMARY.md`](docs/SUMMARY.md)).

- [Quick start](docs/quickstart.md): from a build to a first workflow run.
- Setup: [`orc dev`](docs/setup/dev.md), [control plane and workers](docs/setup/cp-and-workers.md),
  [sandboxes](docs/setup/sandboxes.md).
- [Configuration](docs/configuration.md): the rules of the config files,
  secret refs, proxies, troubleshooting; every key of
  [`orc.yaml`](docs/reference/config/orc.md) and
  [`worker.yaml`](docs/reference/config/worker.md) is in the generated reference.
- Integrations: [GitHub](docs/reference/plugins/github.md),
  [Jira](docs/reference/plugins/jira.md), [Slack](docs/reference/plugins/slack.md),
  [Discord](docs/reference/plugins/discord.md), [Webhook](docs/reference/plugins/webhook.md), [Anthropic](docs/reference/plugins/anthropic.md), [OpenAI](docs/reference/plugins/openai.md).
- Writing workflows: [workflows](docs/workflows.md),
  [nodes](docs/reference/nodes/README.md), [events](docs/reference/events/README.md),
  [the repository manifest](docs/manifest.md).
- How it works inside: [`ARCHITECTURE.md`](ARCHITECTURE.md).
- Vocabulary: the [glossary](AGENTS.md#glossary) in `AGENTS.md`: one name per concept.

## Layout

```
cmd/orc          the binary (wiring, CLI, integration and e2e tests)
cmd/fakeagent     ACP agent driven by a scenario file (tests, make dev)
cmd/fakeservices  fake GitHub and Jira servers for make dev
internal/         core, dsl, expr, engine, nodes, events, cp, worker, agent,
                  durable, store, transport, integrations, sys
web/              the UI (React, Vite), embedded with make build
examples/         demo workflow and make dev configs (dev/)
```

## License

orc is released under the MIT license; see [LICENSE](LICENSE).
