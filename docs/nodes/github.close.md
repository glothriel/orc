# `github.close`

Runs in the control plane: closes a pull request or an issue, with an optional comment.

## Keys

| Key | Type | Required / default | Templated | Meaning |
|---|---|---|---|---|
| `pr` | string `org/repo#N`, `#N` or a number | required | yes | the pull request or issue; a bare number uses `workspace.repo` |
| `comment` | string | none | yes | posted on the target before it is closed |
| `reason` | string (`not_planned`, `completed`) | `not_planned` | yes | why an issue is closed; a pull request is closed without a reason |

## Ports

`done` and `failed`.

## Output

`nodes.<id>`: `error` on a failure; otherwise empty.

## Pitfalls

- A target that is already closed, and a merged pull request, are left as they are: no comment is posted and the node leaves through `done`.
- A `reason` other than `not_planned` and `completed` fails the node, also for a pull request. It is checked when the node runs, as it is templated.
- A missing target, or a `comment` that cannot be posted, leaves through `failed`; the target stays open, as the comment is posted first.
- A bare number needs `workspace.repo`; otherwise write `org/repo#N`.
- It does not accept `workspace`.
- `interrupted`/`terminate`: a started close finishes.

## Example

A cleanup route: when the workflow run fails or is interrupted, the pull request is closed with a comment.

```yaml
version: 1
name: github-close-example
nodes:
  merge:
    type: github.merge
    pr: "acme/app#{{input.pr}}"
    on: { done: done, failed: cleanup, interrupted: cleanup }
  cleanup:
    type: github.close
    pr: "acme/app#{{input.pr}}"
    comment: "Closed: the workflow run did not finish."
    on: { done: bad, failed: bad }
  done: { type: end }
  bad: { type: end, status: failed }
```
