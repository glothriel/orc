# `script`

Runs in the control plane: a JavaScript function body that decides the port and may set variables. No I/O; it is a pure function of the scope.

## Keys

| Key | Type | Required / default | Templated | Meaning |
|---|---|---|---|---|
| `code` | string | required | no (it is code) | the function body; scope variables are `input`, `vars`, `nodes`, plus the functions of `lib/*.js` |

## Ports

The keys of `on`, plus `failed`. The script picks one by returning `{ port }`.

## Output

`nodes.<id>.output`: the `output` the script returned (`null` when none). The returned `vars` (a mapping) update `vars`.

## Pitfalls

- The body must `return` an object `{ port, vars?, output? }`. Anything else, or no string `port`, is an error that ends the workflow run `failed`, not a port.
- The returned port must be a key of the node's `on`: the ports are exactly what you connect, so a typo in the code is only found at run time.
- Returned `vars` are applied when the node leaves, like `set`; `vars` must be an object.
- `code` is not a template: write `vars.x`, not `{{vars.x}}`. YAML quoting still matters for `{`, `:` and `#` in a one-line string; use a block scalar (`|`) for longer code.
- A script cannot touch the network, files or the clock; the result is journaled and not recomputed on a replay.
- Its code is part of the definition's hash; shared helpers live in `lib/*.js` (see [../workflows.md](../workflows.md)).
- `interrupted`/`terminate`: the script runs to its end (it is instant) and then the workflow run is interrupted.

## Example

```yaml
version: 1
name: script-example
input:
  type: object
  required: [items]
nodes:
  decide:
    type: script
    code: |
      if (input.items.length === 0) return { port: 'empty' };
      return { port: 'some', vars: { count: input.items.length }, output: { first: input.items[0] } };
    on: { some: done, empty: nothing, failed: nothing }
  done: { type: end }
  nothing: { type: end }
```
