# `jira.issue`

Runs in the control plane: reads a Jira issue and its comments. Registered only when `orc.yaml` configures Jira. An issue outside `plugins.jira.jql` (when set) is treated as not found.

## Keys

| Key | Type | Required / default | Templated | Meaning |
|---|---|---|---|---|
| `issue` | string (`ABC-1`) | the workflow run's `jira:KEY` subject | yes | the issue |
| `fields` | list of strings | none | yes | names or ids of more fields to return |

## Ports

`done` and `failed`.

## Output

`nodes.<id>`: `key`, `summary`, `description` (as text), `status`, `type`, `priority`, `labels`, `components`, `fix_versions`, `assignee`, `reporter`, `parent`, `subtasks`, `links`, `created`, `updated` (empty values are left out), `fields` (the requested ones), `comments` (`author`, `created`, `text`, and `orc` true for a comment carrying orc's marker) and `comments_total`.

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
