`async` starts work in a child workflow run and goes on at once through `started`. It never waits for the result: the end of the child is the event [`async.finished`](../events/README.md), which a [`wait`](wait.md) takes.

Give exactly one of:

- `node`: an inline node (`type` plus the keys of that type; not `end`, `wait` or `async`). It runs as a one-node workflow in a child workflow run, read-only: its workspace is a detached snapshot of the parent's local branch (workspace mode `snapshot`), so nothing it does is committed or pushed and file edits are lost with the child. Uncommitted edits of the parent are not in the snapshot. The child gets the parent's `input` and a copy of its `vars` and node outputs taken when the async node starts. Its output is the output of the inner node. `workspace` of the async node is merged over the workflow's workspace.
- `run`: the name of a workflow, with `with` as its `input` (as in `map`).

## Concurrency

`concurrency` limits how many children of this node run at once within one workflow run; other nodes and other workflow runs are not counted. Without it children are not limited.

- `max`: integer >= 1, required.
- `on_limit`: `queue` (the default) or `cancel`.

With `queue`, at most `max` children run at once and further children wait and start in order as running ones end. With `cancel`, `max` must be 1: before the new child starts, the unfinished child of the same node and workflow run is displaced, and it ends with status `terminated` and the error `displaced by <child id>`; its `async.finished` is published like any end.

```yaml
- id: scan
  type: async
  concurrency: {max: 2}
  run: scan-one
```

With `queue` the child may still be waiting when `started` is taken: `started` means the child was accepted, not that it began.

## Pitfalls

- The child runs in the sandbox of the parent's sandbox owner; `sandbox.image` is not accepted in the inner node or in a `run` workflow.
- The child id is `<workflow run>/<node>/<node run number>`: the same node run starts one child.
- A parent that ends terminates its running async children.
- `started` carries only `workflow_run_id`; use `wait` with `match: {node: <id>}` for the result.
- A branch that is not on the worker fails the inline node, and the child's end reports it in `async.finished`.
