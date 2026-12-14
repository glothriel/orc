## Pitfalls

- The comment is idempotent **per node run** (marked with the workflow run, node and node run): a retry after a crash updates the same comment, while a new node run (a loop) writes a new one.
- `target` takes a number, so `{{nodes.pr.pr}}` works, but a bare number needs a `workspace.repo`; otherwise write `{{nodes.pr.repo}}#{{nodes.pr.pr}}`.
- It comments as the configured bot, not as `as`; `as` is only a banner for the reader.
- It does not accept `workspace`.
- `interrupted`/`terminate`: a started effect finishes.

## Example

```yaml
version: 1
name: github-comment-example
nodes:
  comment:
    type: github.comment
    target: "acme/app#{{input.pr}}"
    as: reviewer
    body: "Looks good."
    on: { done: done, failed: done }
  done: { type: end }
```
