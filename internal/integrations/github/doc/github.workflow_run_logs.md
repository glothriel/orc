- `logs` is at most 1 MiB. Each job has a heading `=== <workflow> / <job> ===`, then its log. The budget is split evenly between the jobs; a log over its share keeps its end, with a line saying how many bytes of the start were cut.
- `jobs` is a list of `{id, name, workflow, conclusion}` of the jobs in `logs`.

## Permissions

The token of `plugins.github` needs `actions: read`.

## Pitfalls

- The logs of a GitHub workflow run that has not ended may be incomplete, and GitHub deletes old logs: that is a 404 and leaves through `failed`.
- It does not accept `workspace` or `sandbox`.

## Example

```yaml
version: 1
name: github-workflow-run-logs-example
nodes:
  build:
    type: github.workflow_dispatch
    repo: acme/app
    workflow: build.yml
    on: { done: wait-build, failed: bad }
  wait-build:
    type: wait
    event:
      - type: github.workflow_run_completed
        match: { repo: "{{nodes.build.repo}}", run_id: "{{nodes.build.run_id}}" }
    timeout: 30m
    on: { github.workflow_run_completed: check, timeout: bad }
  check:
    type: script
    code: |
      return { port: nodes["wait-build"].data.conclusion === "success" ? "done" : "failed-run" };
    on: { done: done, failed-run: logs }
  logs:
    type: github.workflow_run_logs
    run: "{{nodes.build.url}}"
    failed_only: true
    on: { done: bad, failed: bad }
  done: { type: end }
  bad: { type: end, status: failed }
```
