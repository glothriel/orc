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
