# `end`

Ends the workflow run. It runs in the control plane and has no ports.

## Keys

| Key | Type | Required / default | Templated | Meaning |
|---|---|---|---|---|
| `status` | `success` or `failed` | `success` | no | the workflow run's final status |

## Ports

None. For that reason `end` has no `interrupted` port either.

## Output

`nodes.<id>.status`. The workflow run's `output` mapping of the workflow is evaluated at the end.

## Pitfalls

- `status: failed` is the way to mark a failed or escalated workflow run; a plain `end` is a success.
- An `end` does not accept `workspace`.
- A workflow run that ends through the `interrupted` route ends `interrupted` whatever `status` the `end` has; one that is terminated ends `terminated`.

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
