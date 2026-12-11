# `agent`

Runs one turn of a coding agent (over ACP) on an edge, in the workflow run's workspace. The agent reports through orc's MCP tool; whatever it changed in the writable repositories is committed (and pushed) when the turn ends.

## Keys

| Key | Type | Required / default | Templated | Meaning |
|---|---|---|---|---|
| `role` | string | one of `role` or `prompt` is required | no | name of a role file `prompts/<role>.md` in the workflows directory; its text goes first in the prompt |
| `prompt` | string, or `{file, with}` | see `role` | yes | the task. A string is a template. `file` is a template file in the workflows directory, `with` a mapping of extra scope variables for it |
| `verdicts` | list of strings | none: the single port `done` | no | the decisions the agent chooses from; each is a port. Unique, non-empty, not `failed` |
| `result` | mapping | none | no | JSON Schema of extra fields the agent returns, inline or `{$ref: schemas/x.json}` |
| `session` | string `continue(<agent node>)` | new session | no | continues the agent session of another agent node on the same edge |
| `agent` | string | `claude` | no | which agent the edge starts |
| `commit` | string | `<node>#<number>` | yes | message of the commit of the turn's changes |
| `model` | string | none: the agent's default | yes | model the agent runs with; see [Model](#model) |
| `capabilities` | mapping of name to mapping | none | yes | [capabilities](../capabilities/README.md) granted to the agent: each adds MCP tools to the `orc` tool server. Unknown names fail the node through `failed` |
| `sandbox` | mapping | none | no | `{ image, egress }`: `egress` adds to the agent's `sandbox.egress` of edge.yaml and the workflow's, see [sandbox egress](../workflows.md#sandbox-egress) |

## Model

`model` is set on every node run, also on a continued (`session: continue(...)`) or forked session, through the agent's ACP session config option of category `model`. Absent, or rendered empty, nothing is set and the agent keeps its default. If the agent advertises no `model` option, or the value is not one of its choices, the node fails through `failed` with an error naming the agent, the value and the available choices; there is no fallback. The names are the agent's own, and `orc validate` does not check them.

```yaml
review:
  type: agent
  model: "{{input.model}}"
  prompt: "Review the change."
```

## Ports

The `verdicts` (or `done` without any) and `failed`; also `limit` when the node routes it in `on`. A verdict named `limit` is rejected.

### The `limit` port

When the agent reports a usage or rate limit, a node with `on: { limit: <node> }` leaves through `limit` and nothing is committed (partial work stays in the worktree). Without `on.limit` the limit fails the node like any agent error. Output of that node run: `resets_at` (RFC 3339 UTC, empty when unknown), `limit_type` (empty when unknown) and `session_id`. Typically `limit` goes to a [`wait`](wait.md) with only a `timeout` that goes back to the agent, bounded by a budget (see [limit-wait.yaml](../../examples/limit-wait.yaml)).

Detected per agent (by the name under `agents.<name>` in edge.yaml; other names are not classified):

| Agent | Detected | Reset time |
|---|---|---|
| `claude` | rejected rate limit | known (`resets_at`, `limit_type`) |
| `codex` | `usageLimitExceeded` | unknown |
| `opencode` | API error 429 or limit text | from `retry-after` or `x-ratelimit-reset` when sent, else unknown |

The `codex` and `opencode` adapters rest on unconfirmed fixtures. Where `resets_at` is empty the timeout expression of the example falls back to a fixed duration.

## Output

`nodes.<id>`: `summary` (the agent's own summary), `verdict` (when the node has `verdicts`), every field of `result`, `session_id`, `chat_session_id` (when a side chat can start from it), `prompt` (what was sent), `edge` (which edge ran it) and `error` on a failure.

## Setup in the node panel

The node panel of an `agent` node shows a `Setup` block, collapsed to one line
such as `2 capabilities · 3 proxies · 2 repositories (1 writable)`. Expanded it
lists three sections; an empty one reads `none`.

- Capabilities and proxies (name and settings as in the event) are the
  effective ones: the last `grant` event of the shown node run's job, from the
  same live job events as the transcript, so a late `grant` updates the block.
  Until it arrives the block shows the node's declared `capabilities` and
  `sandbox.egress`, labelled `declared`, with templated values unrendered.
- Repositories (name, branch, `from`, `writable` or `read-only`) are those of
  the job's workspace, read once per job from `GET /api/jobs/{id}/workspace`.
  Without a job, or when the request fails, they read `not run yet`.
- Switching to another node or node run shows the block collapsed. Other node
  types have no block. Tokens and manifests never reach the UI.

## Pitfalls

- The agent must report its result with the orc tool. If it ends the turn without, it gets one reminder; then the node leaves through `failed`.
- `result` may not declare fields orc sets itself (`summary`, `verdict`, `session_id`, `chat_session_id`, `prompt`, `edge`, ...); orc's fields win and validation rejects the schema.
- Prompt text and `role` are separate: `role` is plain text from a file (not a template), `prompt` is rendered. Repository rules from the manifest are added too.
- `session: continue(X)` needs `X` to be another `agent` node that has run already, and the continuation runs on the edge of that run. If its session is gone (the edge lost the workflow run, or `X` has not run) the node errors with an affinity error rather than starting fresh.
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
