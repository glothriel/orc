# jira.write

Gives the agent tools that write to the Jira issues the workflow author names, and to no others. Each tool is offered only when its parameter asks for it.

| Parameter | Type | Required | Meaning |
| --- | --- | --- | --- |
| `issues` | list of keys | yes | the only issues the tools touch (`PROJ-123`) |
| `comment` | boolean | no | offers `jira_add_comment` |
| `labels` | boolean | no | offers `jira_update_labels` |
| `fields` | list | no | field ids or names the agent may edit; a non-empty list offers `jira_editable_fields` and `jira_edit_fields` |

```yaml
nodes:
  work:
    type: agent
    prompt: "Do the work, then report on the issue."
    capabilities:
      jira.write:
        issues: ["{{input.issue}}"]
        comment: true
        labels: true
        fields: ["Story Points"]
```

An `issues` that is missing or holds a bad key, or an unknown parameter, fails the node through `failed` with the reason. A grant without any tool key is accepted and offers no tools.

## The tools

- `jira_add_comment`: `key` and `text`. The comment carries orc's marker, so orc never counts it as a human comment and `jira_get_comments` reports it as `orc`.
- `jira_update_labels`: `key`, `add` and `remove`. A label starting with `orc:` (any case) is refused, in `add` and in `remove`: those labels belong to orc.
- `jira_editable_fields`: `key`. Lists the granted fields the issue lets the agent edit: id, name, type and allowed values (truncated).
- `jira_edit_fields`: `key` and `fields`, a map of field id, or of a name unique on the issue, to its value. Rich-text fields take text; others take their JSON value. A field outside the grant is refused before any request; so is every call when none of the granted fields exists on the issue.

A `key` outside `issues` is refused by every tool before any request. Each successful write is recorded as an effect of the agent's node run (kind `issue`, for example `Comment added to jira:KEY`) and shown on the workflow run's page.

## Edge

Like [`jira.read`](jira.read.md): the tools go through the tunnel to the `jira` proxy of the CP, and the edge opts in with

```yaml
# edge.yaml
plugins:
  jira: {}
```

which offers both `jira.read` and `jira.write`.
