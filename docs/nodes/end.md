# `end`

Ends the instance. It runs in the control plane and has no ports.

## Keys

| Key | Type | Required / default | Templated | Meaning |
|---|---|---|---|---|
| `status` | `success` or `failed` | `success` | no | the instance's final status |

## Ports

None. For that reason `end` has no `interrupted` port either.

## Output

`nodes.<id>.status`. The instance's `output` mapping of the definition is evaluated at the end.

## Pitfalls

- `status: failed` is the way to mark a failed or escalated run; a plain `end` is a success.
- An `end` does not accept `workspace`.
- An instance that ends through the `interrupted` route ends `interrupted` whatever `status` the `end` has; one that is terminated ends `terminated`.

## Example

```yaml
version: 1
name: end-example
nodes:
  hold:
    type: script
    code: "return { port: 'ok' }"
    on: { ok: done, failed: done }
  done: { type: end }
```
