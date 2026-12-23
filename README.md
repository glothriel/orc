# orc

orc is a durable workflow orchestrator for coding agents: a single binary, SQLite, workflows in YAML with JS scripting. It reacts to external events (GitHub, Jira, Slack, Discord, webhooks, cron) and executes complex workflows that mix agents with deterministic nodes and survive restarts.

[Quick start](docs/quickstart.md) · [Documentation](#documentation) · [Architecture](ARCHITECTURE.md)

## Screenshots

<table>
  <tr>
    <td colspan="2" align="center" valign="top">
      <a href="docs/screenshots/workflow-runs.png"><img src="docs/screenshots/workflow-runs.png" alt="Workflow runs" width="100%"></a><br>
      <b>Workflow runs</b><br>
    </td>
  </tr>
  <tr>
    <td width="50%" align="center" valign="top">
      <a href="docs/screenshots/steps.png"><img src="docs/screenshots/steps.png" alt="Steps" width="100%"></a><br>
      <b>Steps</b><br>
    </td>
    <td width="50%" align="center" valign="top">
      <a href="docs/screenshots/graph.png"><img src="docs/screenshots/graph.png" alt="Graph" width="100%"></a><br>
      <b>Graph</b><br>
    </td>
  </tr>
</table>

## Examples

- **Turn a labelled issue into a pull request**: an agent implements it, your
  checks run, the agent fixes what fails ([example](docs/workflows.md#a-complete-example)).
- **Split an issue across repositories**: a planner agent, then tasks in
  dependency order, each with its own developer, reviewer and pull request
  ([demo.yaml](examples/demo.yaml), [demo-task.yaml](examples/demo-task.yaml)).
- **Look after open pull requests**: resolve [merge conflicts](examples/pr-wait.yaml),
  fix [failed CI](examples/pr-final.yaml), answer [review comments](examples/review-replies.yaml) in their threads.
- **Talk to agents**: in a [Slack or Discord thread](docs/reference/nodes/wait.md#pattern-chat-loop),
  or in a [side chat](docs/workflows.md#side-chats) with the agent of a workflow run.
- **Work unattended**: start on a [schedule](docs/workflows.md#trigger),
  [wait out usage limits](examples/limit-wait.yaml), isolate agents in
  [Firecracker sandboxes](docs/setup/sandboxes.md).
- **Extend and test**: add integrations as [JavaScript plugins](docs/plugins.md#script-plugins),
  [test workflows offline](docs/testing.md) with `orc test`.

## Run

Simplest possible example - a webhook, that wakes up claude. Before running download [a release](https://github.com/glothriel/orc/releases) and make sure you have Claude and the
adapter (`npm install -g @agentclientprotocol/claude-agent-acp`) or `opencode` ([agents](docs/setup/agents.md)).

```sh
mkdir -p orc-hello/workflows && cd orc-hello
curl -fsSL https://github.com/glothriel/orc/releases/download/v0.23.0/orc-v0.23.0-linux-amd64.tar.gz | tar xz --strip-components=1

cat > orc.yaml <<'EOF'
listen: { http: "127.0.0.1:8080" }
workflows_dir: ./workflows
auth: { username: admin, password: "env:ORC_UI_PASSWORD" }
plugins:
  webhook: { endpoints: [hello] }
EOF

cat > worker.yaml <<'EOF'
id: laptop
root: ./worker
repos: [glothriel/orc]
agents:
  claude: { command: claude-agent-acp }
EOF

cat > workflows/hello.yaml <<'EOF'
version: 1
name: hello
trigger: { on: webhook.received, match: { endpoint: hello } }
workspace: { repos: [glothriel/orc] }
nodes:
  greet:
    type: agent
    prompt: "Say hi to {{input.event.data.name}} and tell them in one sentence what this repository is."
    on: { done: done, failed: bad }
  done: { type: end }
  bad: { type: end, status: failed }
EOF

ORC_UI_PASSWORD=dev ./orc dev --config orc.yaml --worker worker.yaml
```

From another terminal:

```sh
curl localhost:8080/hooks/webhook/hello -H "Idempotency-Key: $(date +%s)" -d '{"name": "Ada"}'
```

Open <http://localhost:8080> (user `admin`, password `dev`) and watch the agent
say hi. The [`Idempotency-Key`](docs/reference/plugins/webhook.md#3-dedupe) lets you post the same body again.

Next:

- Let an agent open a pull request in your repository: [quick start](docs/quickstart.md).
- See a larger workflow without any account: `make dev` in a clone plays the
  [demo](examples/demo.yaml) with fake GitHub, Jira, Slack and agents (needs Go and Node 24).
- Use another platform: `make build`, then `bin/orc`.
- Move off your laptop: [control plane and workers](docs/setup/cp-and-workers.md).

## Documentation

Also published at <https://glothriel.github.io/orc/>.

- Write workflows: [guide](docs/workflows.md), [node types](docs/reference/nodes/README.md),
  [events](docs/reference/events/README.md), [repository manifest](docs/manifest.md), [skills](docs/skills.md).
- Configure: [rules and troubleshooting](docs/configuration.md),
  [`orc.yaml`](docs/reference/config/orc.md), [`worker.yaml`](docs/reference/config/worker.md),
  [plugins](docs/reference/plugins/README.md).
- Upgrade: one guide per breaking release in `docs/migrations/`.

## Development

`make build`, `make test`, `make test-integration`, `make test-vm`, `make lint`; every target is
described in the [`Makefile`](Makefile). Read [`ARCHITECTURE.md`](ARCHITECTURE.md)
for how it works inside and [`AGENTS.md`](AGENTS.md) for the rules and the
glossary every change follows.

## License

[MIT](LICENSE)
