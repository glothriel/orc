The query run is `(<plugins.jira.jql>) AND (<jql>)`; without `plugins.jira.jql` no scope is applied.

## Pitfalls

- Only the first page is returned; narrow the JQL when `truncated` is true.
- It does not accept `workspace`.

## Example

```yaml
version: 1
name: jira-search-example
nodes:
  find:
    type: jira.search
    jql: "status = Open"
    order: updated
    limit: 20
    on: { done: done, failed: done }
  done: { type: end }
```
