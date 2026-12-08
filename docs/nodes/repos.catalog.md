# `repos.catalog`

Runs in the control plane: lists the repositories of a project from `plugins.jira.projects` together with their [manifests](../manifest.md).

## Keys

| Key | Type | Required / default | Templated | Meaning |
|---|---|---|---|---|
| `project` | string | the key prefix of the workflow run's `jira:KEY-N` subject | yes | a project of `plugins.jira.projects` |

It exists when a plugin with a git host (`plugins.github`) and a plugin with projects (`plugins.jira`) are configured.

## Ports

`done` and `failed`.

## Output

`nodes.<id>`: `project` and `repos`, a list of `{repo, description, base, merge, rules, setup, validate, interfaces}` (lists for `setup`, `validate`, `interfaces`).

## Pitfalls

- A project that is not in `plugins.jira.projects` makes the node error (`project "X" is not in plugins.jira.projects`), as does a workflow run without a `project` and without a Jira subject.
- `base` and `description` fall back to the repository's default branch and GitHub description when the manifest has none; a repository without a manifest gives an otherwise empty one.
- Typical use is `set: { catalog: "{{nodes.repos.repos}}" }`, then `workspace.repos: "{{vars.catalog.map(r => r.repo)}}"` with `mode: read-only` for a planning agent.
- It does not accept `workspace`.
- `interrupted`/`terminate`: it finishes its reads first.

## Example

```yaml
version: 1
name: repos-catalog-example
vars: { catalog: [] }
nodes:
  repos:
    type: repos.catalog
    project: DEMO
    set: { catalog: "{{nodes.repos.repos}}" }
    on: { done: done, failed: done }
  done: { type: end }
```
