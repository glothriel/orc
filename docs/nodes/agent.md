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
| `on_limit` | boolean | `false` | no | adds the port `limit`: when the agent hits a usage or rate limit the node leaves through it instead of failing. A verdict named `limit` is then rejected |
| `capabilities` | mapping of name to mapping | none | yes | [capabilities](../capabilities/README.md) granted to the agent: each adds MCP tools to the `orc` tool server. Unknown names fail the node through `failed` |

## Ports

The `verdicts` (or `done` without any) and `failed`; with `on_limit: true` also `limit`.

### The `limit` port

When the agent reports a usage or rate limit, the node leaves through `limit` and nothing is committed (partial work stays in the worktree). Without `on_limit` the limit fails the node like any agent error. Output of that node run: `resets_at` (RFC 3339 UTC, empty when unknown), `limit_type` (empty when unknown) and `session_id`. Typically `limit` goes to a [`sleep`](sleep.md) that goes back to the agent, bounded by a budget (see [limit-sleep.yaml](../../examples/limit-sleep.yaml)).

Detected per agent (by the name under `agents.<name>` in edge.yaml; other names are not classified):

| Agent | Detected | Reset time |
|---|---|---|
| `claude` | rejected rate limit | known (`resets_at`, `limit_type`) |
| `codex` | `usageLimitExceeded` | unknown |
| `opencode` | API error 429 or limit text | from `retry-after` or `x-ratelimit-reset` when sent, else unknown |

The `codex` and `opencode` adapters rest on unconfirmed fixtures. Where `resets_at` is empty a `sleep` with `until` errors: use `duration` there.

## Output

`nodes.<id>`: `summary` (the agent's own summary), `verdict` (when the node has `verdicts`), every field of `result`, `session_id`, `chat_session_id` (when a side chat can be opened), `prompt` (what was sent), `edge` (which edge ran it) and `error` on a failure.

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
