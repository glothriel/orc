A `target` is tried as `origin/<target>` first (a branch name means the freshly fetched head of the remote branch, never a stale local one), then as given (a tag or a sha).

## Pitfalls

- The job uses the `light` concurrency pool; the node has no `concurrency_pool` key.
- The tag is never moved or forced: a name that exists in the workspace or on the remote leaves through `failed`, as do an invalid name, a `target` that does not resolve to a commit and a push the remote or the proxy refuses. When the push fails the local tag is deleted.
- The job's grant allows the push of this one tag of the workspace's repository and no branch; the CP's `github` proxy refuses any other ref (see [GitHub](../plugins/github.md#sandbox-egress)). Tag protection rules of the repository can still refuse the push.
- A pushed tag triggers the GitHub workflows that listen to tags.
- It works on the only writable repository (else the only repository); with several writable ones, narrow the node's `workspace`.
- The tag name comes from the workflow, for example from its `input` or from an `agent` result; a `github.pr_merged` event has no tag.
- `interrupted`/`terminate`: the job is cancelled; a push already done stays done.

## Example

Merge the pull request, let an agent decide the version, tag the merged base head:

```yaml
version: 1
name: merge-then-tag
workspace: { repo: "{{input.repo}}", branch: "{{input.branch}}" }
defaults: { on: { failed: bad } }
nodes:
  merge:
    type: github.merge
    pr: "{{input.pr}}"
    on: { done: version }
  version:
    type: agent
    prompt: "Pick the next version for the merged changes, such as v1.4.0."
    result:
      type: object
      required: [tag]
      properties:
        tag: { type: string }
    on: { done: tag }
  tag:
    type: git.tag
    name: "{{nodes.version.tag}}"
    message: "Release {{nodes.version.tag}}"
    on: { done: done }
  done: { type: end }
  bad: { type: end, status: failed }
```
