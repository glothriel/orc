# Tools

A tool is a named set of MCP tools the worker adds to the `orc` MCP server of an agent job, next to `submit_result`. The workflow author grants tools on an [`agent`](../reference/nodes/agent.md) node with `tools`: a mapping from tool name to its parameters.

```yaml
nodes:
  fix:
    type: agent
    prompt: "Fix it."
    tools:
      some.tool: { param: "{{input.value}}" }
```

- Nothing is granted without `tools`: the agent only has `submit_result`.
- The parameters are templated like other node values; a value that is exactly one template keeps its type.
- The tools run in the worker process and are served only to the grant of that job; another job's grant does not reach them.
- Tool names are checked when the job starts on the worker, because the worker registers them. An unknown name, parameters the tool rejects, or a tool named like another tool (for example `submit_result`) make the node leave through `failed` with the reason.

## Available tools

- [`github.workflow-run-logs`](../reference/tools/github.workflow-run-logs.md): the logs of the jobs of granted GitHub workflow runs.
- [`jira.read`](../reference/tools/jira.read.md): search and read Jira issues within a granted JQL scope.
- [`jira.write`](../reference/tools/jira.write.md): comment on, label and edit fields of granted Jira issues.
