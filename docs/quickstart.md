# Quick start

One path: `orc dev` (control plane and one worker in a single process) on your
machine, one GitHub repository, the Claude agent. At the end an agent has
changed the repository and orc has opened a pull request. Other setups:
[`setup/`](setup/dev.md).

## Requirements

- Linux or macOS, `git`, and push access to the repository from your user
  (SSH key or credential helper): the `host` sandbox driver runs git as you.
- Go (version in `go.mod`) and Node 24, to build.
- The Claude ACP adapter `claude-agent-acp` on `PATH`, logged in to Claude
  (or with `ANTHROPIC_API_KEY` in its environment).
- A GitHub personal access token with access to the repository: contents,
  pull requests and issues read/write, and `actions: read`
  ([the GitHub plugin](reference/plugins/github.md)).

Details per variant: [`setup/dev.md`](setup/dev.md).

## 1. Build

```sh
git clone https://github.com/glothriel/orc && cd orc
make build          # bin/orc, with the UI embedded
```

## 2. Create a working directory

```sh
mkdir -p ~/orc-quickstart/workflows && cd ~/orc-quickstart
```

Replace `YOUR-ORG/YOUR-REPO` below with your repository (a throw-away one is
best: the agent pushes a branch and opens a pull request).

`orc.yaml`:

```yaml
listen: { http: "127.0.0.1:8080" }
data_dir: ./data
workflows_dir: ./workflows
auth: { username: admin, password: "env:ORC_UI_PASSWORD" }
plugins:
  github:
    token: "env:GITHUB_TOKEN"
    repos: [YOUR-ORG/YOUR-REPO]
```

`worker.yaml`:

```yaml
id: laptop
root: ./worker
git_url: "git@github.com:{repo}.git"   # https://github.com/{repo}.git with a credential helper
repos: [YOUR-ORG/YOUR-REPO]
agents:
  claude: { command: claude-agent-acp }
```

`workflows/hello.yaml`: sync with the base branch, one agent turn, push,
pull request.

```yaml
version: 1
name: hello
input:
  type: object
  required: [repo, task, branch]
  properties:
    repo: { type: string }
    task: { type: string }
    branch: { type: string }
workspace:
  repo: "{{input.repo}}"
  branch: "orc/{{input.branch}}"
defaults: { on: { failed: bad } }
nodes:
  sync:
    type: git.sync-base
    on: { up-to-date: work, merged: work, conflict: bad }
  work:
    type: agent
    prompt: "{{input.task}}"
    on: { done: push }
  push:
    type: git.push
    message: "orc: {{input.task}}"
    on: { done: pr }
  pr:
    type: github.pr
    title: "orc: {{input.task}}"
    body: "{{nodes.work.summary}}"
    on: { done: done }
  done: { type: end }
  bad: { type: end, status: failed }
```

## 3. Validate

```sh
export ORC_UI_PASSWORD=dev GITHUB_TOKEN=ghp_...   # your token
/path/to/orc/bin/orc validate --config orc.yaml workflows
```

It prints `ok hello <hash>`. Errors carry the line of the workflow.

## 4. Run a workflow run

```sh
/path/to/orc/bin/orc dev --config orc.yaml --worker worker.yaml \
  --start hello \
  --input repo=YOUR-ORG/YOUR-REPO \
  --input branch=readme-hello \
  --input task="Add a line about orc to README.md"
```

`orc dev` prints `started <workflow-run-id>` and keeps running; open
<http://localhost:8080> (user `admin`, password `dev`) to see the graph and the
live agent transcript. When the workflow run ends, the pull request is on GitHub.
`Ctrl-C` stops orc; a restart resumes unfinished workflow runs where they stopped.
Add `--exit` to leave when the workflow run finishes.

With `orc dev` already running, start further workflow runs through the API from
another terminal:

```sh
ORC_UI_PASSWORD=dev orc start hello --input repo=YOUR-ORG/YOUR-REPO \
  --input branch=another --input task="..."
```

## If it does not work

- `environment variable ... is not set`: export the variable named by the
  ref key (`env:NAME`).
- The `agent` node run fails to start: `claude-agent-acp` is not on `PATH` (or give
  its path in `command`).
- Clone or push fails: run `git ls-remote git@github.com:YOUR-ORG/YOUR-REPO.git`
  as the same user.
- More in [`configuration.md`](configuration.md#troubleshooting).

## Next

- Triggers, nodes and review loops: [`workflows.md`](workflows.md),
  [`reference/nodes/`](reference/nodes/README.md); the demo `examples/demo.yaml` uses every node.
- Webhooks, Jira, GitHub App: [the GitHub plugin](reference/plugins/github.md),
  [the Jira plugin](reference/plugins/jira.md).
- Separate control plane and workers, sandboxes: [`setup/cp-and-workers.md`](setup/cp-and-workers.md),
  [`setup/sandboxes.md`](setup/sandboxes.md).
