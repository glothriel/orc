# Setup: control plane and edges

`orc cp` and `orc edge` run the same two halves as [`orc dev`](dev.md) as
separate processes, possibly on separate machines. Use it when the CP should
live on a server (webhooks, secrets) and the work should run elsewhere (a
build machine, your laptop, several edges).

## What runs where

| Process | Runs | Holds |
|---|---|---|
| `orc cp --config orc.yaml` | workflow interpretation (SQLite in `data_dir`), HTTP (API, UI, `/hooks/`), gRPC for edges, pollers, egress to model APIs and git | GitHub/Jira tokens, webhook secrets, model API keys (`proxies`), UI password, one token per edge |
| `orc edge --config edge.yaml` | git worktrees, checks, agents, sandboxes | the edge token; no model API keys when sandboxes use proxies |

- Ports: `listen.http` (default none: set it) and `listen.grpc` (default
  `:9090`) of `orc.yaml`. Edges dial the CP's gRPC address (`cp.addr` of
  `edge.yaml`); the CP never dials an edge, so edges need no inbound port.
- gRPC is plain (TLS ends at a reverse proxy in front of the CP): keep it on a
  private network, a VPN or an SSH tunnel, or terminate TLS in a proxy; do not
  expose it as is.
- Edge tokens: for each edge a line in `orc.yaml` and a matching variable on the edge:

  ```yaml
  # orc.yaml
  edges:
    - { id: build1, token: "env:ORC_EDGE_BUILD1_TOKEN" }
  ```

  ```yaml
  # edge.yaml
  id: build1
  cp: { addr: "cp.internal:9090", token: "env:ORC_EDGE_TOKEN" }
  ```

  The same random value goes into `ORC_EDGE_BUILD1_TOKEN` on the CP and
  `ORC_EDGE_TOKEN` on the edge (for example `head -c16 /dev/urandom | xxd -p`).
  The CP resolves an edge's token when the edge connects, so an unset variable or an unreachable store refuses that edge, never the start; `edge.yaml` takes `env:` refs only.
- Several edges: one `edges:` entry and one `id` each; each edge lists the
  repositories it serves in `repos`.
- Start the CP first, then the edges; an edge reconnects with backoff (1 s to 30 s) when the CP restarts.
  A CP restart resumes unfinished workflow runs.
- `--start <workflow>` also works on `orc cp`.

```sh
export ORC_UI_PASSWORD=... GITHUB_TOKEN=... ORC_EDGE_BUILD1_TOKEN=...
orc cp --config orc.yaml          # on the server
export ORC_EDGE_TOKEN=...         # the same value as ORC_EDGE_BUILD1_TOKEN
orc edge --config edge.yaml       # on the build machine
```

The edge `git_url` defaults to `https://github.com/{repo}.git`, which a
sandbox reaches through the github plugin's `github` proxy on the CP; see
[`sandboxes.md`](sandboxes.md).

## Host requirements

CP host:

- OS: Linux or macOS; a built `bin/orc` (Go and Node only to build).
- Disk for `data_dir` (`orc.db`, `dbos.db`: SQLite, one CP process per `data_dir`).
- Inbound: `listen.http` (webhooks, UI) and `listen.grpc` (edges); outbound
  HTTPS to GitHub, Jira and the model APIs.
- No `git`, Docker, `/dev/kvm` or root needed on the CP.

Edge host:

- OS: Linux for `firecracker`; Linux or macOS for `host`.
- `git`, and the agent on `PATH` (`claude-agent-acp`).
- Outbound to the CP's gRPC address. With `host`, also whatever git and the
  agent reach themselves.
- Disk for `root` (default `~/.orc`: bare clones, worktrees, sandboxes).
- `firecracker` only: `docker` (user in the `docker` group), `/dev/kvm`,
  `/dev/net/tun`, see [`sandboxes.md`](sandboxes.md). Root is not needed.
- Not needed: Go, Node (only to build).

## Retries and the 503 signal

The control plane's egress repeats a request up to 3 attempts, with a growing
backoff, when the upstream did not process it (a refused stream, GOAWAY, a
lost or reset connection), when it answers 502, 503 or 504 to a GET or HEAD
(or to a request the proxy's plugin declares repeatable, such as a git fetch)
and when it answers 429 or a rate limit the plugin recognises, after its
`Retry-After` (the total wait of one request is at most 30 s). A request body
above 1 MiB is kept in a temporary file until the response is closed.

For the git host proxies the final transient failure reaches git as `503`
with `Retry-After`, so the edge knows it may try again; an upstream 5xx on a
request that cannot be repeated (a push) is `502`. Other proxies (model
providers, registries) pass the upstream's final 429 or 5xx through unchanged.
