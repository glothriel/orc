## Pitfalls

- The reply is idempotent **per node run** (marked with the workflow run, node and node run): a retry finds the marked reply in the thread and posts nothing, while a new node run (a loop) posts a new reply.
- A comment id that is unknown, or belongs to another pull request, fails with an error naming the comment and the pull request. So does a closed or locked pull request, and a `body` that renders empty.
- The reply is a review written by orc: its comment carries a marker, so it never wakes a `wait` on `github.pr_review_submitted`.
- It replies as the configured bot, not as `as`; `as` is only a banner for the reader.
- It does not accept `workspace` or `sandbox`.
- `interrupted`/`terminate`: a started effect finishes.

## Example

See `examples/review-replies.yaml`: it waits for a review, lets an agent return `[{comment_id, body}]` and runs this node per item in a `map`.

```yaml
version: 1
name: github-review-reply-example
nodes:
  reply:
    type: github.review_reply
    target: "acme/app#{{input.pr}}"
    comment_id: "{{input.comment_id}}"
    as: developer
    body: "Fixed."
    on: { done: done, failed: done }
  done: { type: end }
```
