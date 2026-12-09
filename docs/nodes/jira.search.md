# `jira.search`

Runs in the control plane: searches Jira issues. Registered only when `orc.yaml` configures Jira. The query run is `(<plugins.jira.jql>) AND (<jql>)`; without `plugins.jira.jql` no scope is applied.

## Keys

| Key | Type | Required / default | Templated | Meaning |
|---|---|---|---|---|
| `jql` | string | required | yes | the JQL |
| `order` | string | none | yes | `updated`, `created` or `key` |
| `fields` | list of strings | none | yes | ids of more fields to return |
| `limit` | number | 50 | yes | 1 to 100 |

## Ports

`done` and `failed`.

## Output

`nodes.<id>`: `issues` (each with `key`, `summary`, `status`, `labels`, `updated` and the requested `fields`) and `truncated`, true when more issues match than `limit`.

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
