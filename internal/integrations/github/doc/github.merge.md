## Pitfalls

- An already merged pull request is not an error: the node leaves through `done`.
- The default method comes from the target repository's [manifest](../../manifest.md) (`merge`), not from the repository settings.
- Branch protection, required reviews and failing checks refuse the merge: the node leaves through `failed`.
- A bare number needs `workspace.repo`; otherwise write `org/repo#N`.
- It does not accept `workspace`.
- `interrupted`/`terminate`: a started merge finishes.

## Example

```yaml
version: 1
name: github-merge-example
nodes:
  merge:
    type: github.merge
    pr: "acme/app#{{input.pr}}"
    method: squash
    on: { done: done, failed: bad }
  done: { type: end }
  bad: { type: end, status: failed }
```
