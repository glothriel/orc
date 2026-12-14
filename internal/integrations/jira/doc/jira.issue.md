An issue outside `plugins.jira.jql` (when set) is treated as not found. The outputs `comments` hold `author`, `created`, `text`, and `orc`, true for a comment carrying orc's marker; empty values are left out of the issue's outputs.

## Pitfalls

- `comments` holds the first 100 comments; `comments_total` is the real count.
- An unknown issue, or one outside the scope, fails the node (`failed`).
- Without `issue` the workflow run must have been started with a `jira:KEY` subject; otherwise the node errors.
- It does not accept `workspace`.

## Example

```yaml
version: 1
name: jira-issue-example
nodes:
  read:
    type: jira.issue
    fields: ["Story Points"]
    on: { done: done, failed: done }
  done: { type: end }
```
