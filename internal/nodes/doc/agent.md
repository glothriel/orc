## Sandbox

The node accepts the generic `sandbox` mapping `{ image, access }`: `access` adds to the agent's `sandbox.access` of worker.yaml and the workflow's, see [sandbox access](../../workflows.md#sandbox-access). The `capabilities` it grants are described in [capabilities](../../capabilities/README.md). Unknown capability names fail the node through `failed`.

## The `limit` port

When the agent reports a usage or rate limit, a node with `on: { limit: <node> }` leaves through `limit` and nothing is committed (partial work stays in the worktree). Without `on.limit` the limit fails the node like any agent error. Output of that node run: `resets_at` (RFC 3339 UTC, empty when unknown), `limit_type` (empty when unknown) and `session_id`. Typically `limit` goes to a [`wait`](wait.md) with only a `timeout` that goes back to the agent, bounded by a budget (see [limit-wait.yaml](../../../examples/limit-wait.yaml)).

Detected per agent (by the name under `agents.<name>` in worker.yaml; other names are not classified):

| Agent | Detected | Reset time |
|---|---|---|
| `claude` | rejected rate limit | known (`resets_at`, `limit_type`) |
| `codex` | `usageLimitExceeded` | unknown |
| `opencode` | API error 429 or limit text | from `retry-after` or `x-ratelimit-reset` when sent, else unknown |

The `codex` and `opencode` adapters rest on unconfirmed fixtures. Where `resets_at` is empty the timeout expression of the example falls back to a fixed duration.

## Model

`model` is set on every node run, also on a continued (`session: continue(...)`) or forked session, through the agent's ACP session config option of category `model`. Absent, or rendered empty, nothing is set and the agent keeps its default. If the agent advertises no `model` option, or the value is not one of its choices, the node fails through `failed` with an error naming the agent, the value and the available choices; there is no fallback. The names are the agent's own, and `orc validate` does not check them.

```yaml
review:
  type: agent
  model: "{{input.model}}"
  prompt: "Review the change."
```

## Setup in the node panel

The node panel of an `agent` node shows a `Setup` block, collapsed to one line
such as `2 capabilities · 3 proxies · 2 repositories (1 writable)`. Expanded it
lists three sections; an empty one reads `none`.

- Capabilities and proxies (name and settings as in the event) are the
  effective ones: the last `grant` event of the shown node run's job, from the
  same live job events as the transcript, so a late `grant` updates the block.
  Until it arrives the block shows the node's declared `capabilities` and
  `sandbox.access`, labelled `declared`, with templated values unrendered.
- Repositories (name, branch, `from`, `writable` or `read-only`) are those of
  the job's workspace, read once per job from `GET /api/jobs/{id}/workspace`.
  Without a job, or when the request fails, they read `not run yet`.
- Switching to another node or node run shows the block collapsed. Other node
  types have no block. Tokens and manifests never reach the UI.

## Pitfalls

- The agent must report its result with the orc tool. If it ends the turn without, it gets one reminder; then the node leaves through `failed`.
- `result` may not declare fields orc sets itself (`summary`, `verdict`, `session_id`, `chat_session_id`, `prompt`, `worker`, ...); orc's fields win and validation rejects the schema.
- Prompt text and `role` are separate: `role` is plain text from a file (not a template), `prompt` is rendered. Repository rules from the manifest are added too.
- `session: continue(X)` needs `X` to be another `agent` node that has run already, and the continuation runs on the worker of that run. If its session is gone (the worker lost the workflow run, or `X` has not run) the node errors with an affinity error rather than starting fresh.
- `session: continue(vars.NAME)` continues the session held by the variable `NAME`, a mapping with `session_id` and `worker` (for example set from an `async.finished` event by a `wait`). The variable is checked at run time; a missing `session_id` or `worker` is an affinity error.
- In the child of an inline async node every `continue(...)` forks: the agent opens a new session from the source, which stays unchanged. An agent that cannot fork fails with an affinity error. In any other node the session resumes in place.
- The first prompt of a new session starts with a short paragraph that says the agent runs in a node of an orc workflow run, with links to these docs; a continued session (`session: continue(X)`) does not get it again.
- The commit of the turn happens only when the agent returned a result; after `failed` nothing is committed.
- Only writable repositories are committed. With a read-only workspace (`mode: read-only`) the agent can read but nothing is saved.
- `interrupted`/`terminate`: the running job is cancelled; the turn's changes stay in the worktree.

## Example

```yaml
version: 1
name: agent-example
workspace: { repo: acme/app, branch: "bot/{{input.issue}}" }
input:
  type: object
  required: [issue]
defaults: { on: { failed: bad } }
nodes:
  review:
    type: agent
    prompt: "Review the change for {{input.issue}} and decide."
    verdicts: [approve, changes]
    result:
      type: object
      properties:
        comments: { type: array, items: { type: string } }
    on: { approve: done, changes: bad }
  done: { type: end }
  bad: { type: end, status: failed }
```
