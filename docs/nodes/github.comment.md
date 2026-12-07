# `github.comment`

Runs in the control plane: writes a comment on a pull request, or updates the one this node run already wrote.

## Keys

| Key | Type | Required / default | Templated | Meaning |
|---|---|---|---|---|
| `target` | string `org/repo#N`, `#N` or a number | required | yes | the pull request; a bare number uses the workspace's only writable repository |
| `body` | string | required | yes | comment text |
| `as` | string | none | yes | a role name; the comment starts with the banner `> **orc** · <as>` |

## Ports

`done` and `failed`.

## Output

`nodes.<id>`: `url`, `id` of the comment, `error`.

## Pitfalls

- The comment is idempotent **per node run** (marked with the workflow run, node and node run): a retry after a crash updates the same comment, while a new node run (a loop) writes a new one.
- `target` takes a number, so `{{nodes.pr.pr}}` works, but a bare number needs the workspace to have exactly one writable repository (`repo` plus a writable `repos` entry is two: no default); otherwise write `{{nodes.pr.repo}}#{{nodes.pr.pr}}`.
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
