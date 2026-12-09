# jira.read

Gives the agent the tools `jira_search`, `jira_get_issue` and `jira_get_comments`: it reads Jira issues, only within the scope the workflow author grants. Orc enforces the scope; the prompt does not.

| Parameter | Type | Required | Meaning |
| --- | --- | --- | --- |
| `jql` | string | yes | the scope: every search is `(<jql>) AND (<the agent's jql>)`, and an issue is read only if it matches it |

```yaml
nodes:
  triage:
    type: agent
    prompt: "Find related issues and summarize them."
    capabilities:
      jira.read: { jql: "project = SHOP AND labels = orc" }
```

The parameters are templated like other node values. A `jql` that is empty, has unbalanced parentheses, closes a parenthesis below depth 0 or contains `ORDER BY` (outside quoted strings) fails the node through `failed` with the reason.

## The tools

- `jira_search`: `jql` (no `ORDER BY`), `order` (`updated`, `created` or `key`), `fields` (extra field ids), `limit` (1 to 50, default 50) and `page_token` (the `nextPageToken` of the previous answer). Returns key, summary, status, labels and updated of each issue, plus the requested fields.
- `jira_get_issue`: `key` and optional `fields` (names or ids). Returns summary, description as text, status, type, priority, labels, components, fix versions, assignee, reporter, parent, subtasks, issue links, created and updated; empty fields are left out.
- `jira_get_comments`: `key`, `start` and `limit` (1 to 50). Returns author, created and text of each comment; `orc` is true for a comment carrying orc's marker.

## Limits

- An issue outside the scope and an unknown key give the same error.
- An answer is at most 100 KiB.

## Edge

The tools read through the edge's tunnel to the CP's `jira` [proxy](../integrations/jira.md#5-agents-capabilities-and-the-proxy), which the jira plugin provides, so the agent never holds a token. It works with the `host` and `firecracker` sandbox drivers. The edge opts in with an empty section; without it the capability is not offered and granting it fails as an unknown capability:

```yaml
# edge.yaml
plugins:
  jira: {}
```

The control plane needs `plugins.jira` too: an edge with `plugins.jira` is rejected when it connects to a control plane without the proxy `jira`.
