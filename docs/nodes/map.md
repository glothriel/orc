# `map`

Runs in the control plane: starts a child workflow run of another workflow for every element of a list, optionally ordered as a DAG and with concurrency limits, and collects their results.

## Keys

| Key | Type | Required / default | Templated | Meaning |
|---|---|---|---|---|
| `items` | list (after rendering) | required | yes | the elements; a template that renders to a list, e.g. `"{{vars.tasks}}"` |
| `key` | string | required | yes | unique key per item, a non-empty string or number; scope has `item` |
| `run` | string | required | no | name of the workflow each child runs; it must exist |
| `with` | mapping | `{}` | yes | the child's `input`; scope has `item` and `needs_results` (outputs of the items it needs, by key) |
| `needs` | list of keys | none | yes | per item, the keys it waits for |
| `group` | string | none | yes | per item, the group used by `per_group` |
| `sandbox` | `own` or `parent` | `own` | no | whose sandbox the children run in: `own` gives every child a sandbox of its own, `parent` runs them in the sandbox of this workflow run's owner |
| `concurrency` | mapping `{total, per_group}` | unlimited | no | positive integers; at most `total` children at once, at most `per_group` per group |

## Ports

`done` (every item done), `failed` (some item failed or was blocked) and `invalid` (the items could not be expanded).

## Output

`nodes.<id>`: `results` (mapping from key to the **output of the child**, its `output` mapping, only for done items), `failed` (list of keys), `blocked` (keys that never ran because something they need failed), `error`. On `invalid`: `errors` (list) and `error`.

## Pitfalls

- `invalid` is a port of its own: a duplicate key, an unknown key in `needs`, a `needs` cycle, an empty key or `items` that is not a list. It is raised before any child starts; connect it.
- `failed` still returns `results` of the items that finished, so a workflow can report partial work. Items that depend on a failed one are `blocked`, they do not run.
- `run` is resolved to the **latest** version of that workflow when the map expands, and pinned for this expansion (children of one map run the same hash).
- Items are matched by `key` when the map is run again: done items keep their result and are not run twice, others get a new attempt. Keys must therefore be stable.
- Children run as their own workflow runs with ids `<workflow run>/<node>/<key>` and inherit the subject. Their workflow needs an `input` that fits `with`.
- The child's workspace is its own: the parent's workspace is not shared. Give the children distinct branches, and use `group` with `per_group: 1` for items that touch the same repository.
- With `sandbox: parent` the children share one sandbox (created by the first child's job if the parent has none; with nested maps on `parent` all share the outermost owner's). Each child's workspace is still its own directory inside it (`work/<run>/...`); the bare clones are shared. The costs:
  - weaker isolation between siblings: they run as the same user and can read and change each other's files, processes and credentials;
  - CPU and RAM of the sandbox are shared by all children, so `concurrency` bounds the load; there is no per-child limit;
  - shared failure: if the sandbox dies or is destroyed, every child on it is affected.
- Use `own` (the default) for children that must not see each other. The sandbox lives until the owner ends, which happens after its children; a child's end removes only its own workspace.
- Not accepted: `workspace`. `sandbox` must be `own` or `parent`, not a template. On `map` it stays a string; on other nodes it is a mapping (`sandbox: { image: ... }`).
- Images ([sandbox image](../workflows.md#sandbox-image)): a child with `own` takes the parent's workflow-level image as its default and may override it. A child with `parent` cannot switch the shared sandbox: without `sandbox.image` it uses the sandbox's current image, and one that renders to another image fails naming both. `orc validate` rejects `sandbox: parent` when the child workflow names an image at workflow level or in any node.
- `interrupted`: the map starts no more items and waits for all children, which are interrupted too and each end through their own route; a child that ends that way is a failed item. `terminate`: the children are terminated and count as failed items.

## Example

`build-task` is a second workflow in the same directory:

```yaml
version: 1
name: build-task
input:
  type: object
  required: [task]
nodes:
  finish:
    type: script
    code: "return { port: 'ok', output: { id: input.task.id } }"
    on: { ok: done, failed: done }
  done: { type: end }
```

```yaml
version: 1
name: map-example
vars: { tasks: [{ id: a, deps: [] }, { id: b, deps: [a] }] }
nodes:
  tasks:
    type: map
    items: "{{vars.tasks}}"
    key: "{{item.id}}"
    needs: "{{item.deps}}"
    concurrency: { total: 2 }
    run: build-task
    with: { task: "{{item}}" }
    on: { done: done, failed: bad, invalid: bad }
  done: { type: end }
  bad: { type: end, status: failed }
```
