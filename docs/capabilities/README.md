# Capabilities

A capability is a named set of MCP tools the worker adds to the `orc` MCP server of an agent job, next to `submit_result`. The workflow author grants capabilities on an [`agent`](../reference/nodes/agent.md) node with `capabilities`: a mapping from capability name to its parameters.

```yaml
nodes:
  fix:
    type: agent
    prompt: "Fix it."
    capabilities:
      some.capability: { param: "{{input.value}}" }
```

- Nothing is granted without `capabilities`: the agent only has `submit_result`.
- The parameters are templated like other node values; a value that is exactly one template keeps its type.
- The tools run in the worker process and are served only to the grant of that job; another job's grant does not reach them.
- Capability names are checked when the job starts on the worker, because the worker registers them. An unknown name, parameters the capability rejects, or a tool named like another tool (for example `submit_result`) make the node leave through `failed` with the reason.

## Available capabilities

- [`github.workflow-run-logs`](../reference/capabilities/github.workflow-run-logs.md): the logs of the jobs of granted GitHub workflow runs.
- [`jira.read`](../reference/capabilities/jira.read.md): search and read Jira issues within a granted JQL scope.
- [`jira.write`](../reference/capabilities/jira.write.md): comment on, label and edit fields of granted Jira issues.
