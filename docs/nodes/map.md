# `map`

Runs in the control plane: starts a child workflow run of another definition for every element of a list, optionally ordered as a DAG and with concurrency limits, and collects their results.

## Keys

| Key | Type | Required / default | Templated | Meaning |
|---|---|---|---|---|
| `items` | list (after rendering) | required | yes | the elements; a template that renders to a list, e.g. `"{{vars.tasks}}"` |
| `key` | string | required | yes | unique key per item, a non-empty string or number; scope has `item` |
| `run` | string | required | no | name of the definition each child runs; it must exist |
| `with` | mapping | `{}` | yes | the child's `input`; scope has `item` and `needs_results` (outputs of the items it needs, by key) |
| `needs` | list of keys | none | yes | per item, the keys it waits for |
| `group` | string | none | yes | per item, the group used by `per_group` |
| `concurrency` | mapping `{total, per_group}` | unlimited | no | positive integers; at most `total` children at once, at most `per_group` per group |

## Ports

`done` (every item done), `failed` (some item failed or was blocked) and `invalid` (the items could not be expanded).

## Output

`nodes.<id>`: `results` (mapping from key to the **output of the child**, its `output` mapping, only for done items), `failed` (list of keys), `blocked` (keys that never ran because something they need failed), `error`. On `invalid`: `errors` (list) and `error`.

## Pitfalls

- `invalid` is a port of its own: a duplicate key, an unknown key in `needs`, a `needs` cycle, an empty key or `items` that is not a list. It is raised before any child starts; connect it.
- `failed` still returns `results` of the items that finished, so a workflow can report partial work. Items that depend on a failed one are `blocked`, they do not run.
- `run` is resolved to the **latest** version of that definition when the map expands, and pinned for this expansion (children of one map run the same hash).
- Items are matched by `key` when the map is visited again: done items keep their result and are not run twice, others get a new attempt. Keys must therefore be stable.
- Children run as their own workflow runs with ids `<workflow run>/<node>/<key>` and inherit the subject. Their definition needs an `input` that fits `with`.
- The child's workspace is its own: the parent's workspace is not shared. Give the children distinct branches, and use `group` with `per_group: 1` for items that touch the same repository.
- Not accepted: `workspace`.
- `interrupted`: the map starts no more items and waits for all children, which are interrupted too and each end through their own route; a child that ends that way is a failed item. `terminate`: the children are terminated and count as failed items.

## Example

`build-task` is a second definition in the same directory:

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
