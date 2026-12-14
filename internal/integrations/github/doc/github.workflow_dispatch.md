## Permissions

The token of `plugins.github` needs `actions: write` (a fine-grained token or a GitHub App) to dispatch.

## Pitfalls

- Against github.com (empty `plugins.github.api_url`) the dispatch asks GitHub for run details and takes the run from the answer; no input is added.
- With `plugins.github.api_url` set (GitHub Enterprise Server) the API returns no run. orc then passes the input `orc_dispatch_id` and finds the GitHub workflow run whose display title contains it. The GitHub workflow must declare the input and use it in `run-name`:

  ```yaml
  on:
    workflow_dispatch:
      inputs:
        orc_dispatch_id: { type: string }
  run-name: "build ${{ inputs.orc_dispatch_id }}"
  ```

  A workflow without the input, and a run not found within 2 minutes, leave through `failed` naming it. A replayed node does not dispatch twice.
- On github.com, if the control plane stops after GitHub accepted the dispatch and before orc recorded it, the replay dispatches once more.
- A repository outside `plugins.github.repos`, a `ref` or `inputs` GitHub rejects (422), a 403 and a 404 leave through `failed` with the reason.
- It does not accept `workspace` or `sandbox`.
- `interrupted`/`terminate`: a started dispatch finishes.

## Example

The node does not wait. To act on the end of the GitHub workflow run, `wait` for [`github.workflow_run_completed`](../events/github.workflow_run_completed.md) and branch on its `conclusion`:

```yaml
version: 1
name: github-workflow-dispatch-example
nodes:
  build:
    type: github.workflow_dispatch
    repo: acme/app
    workflow: build.yml
    ref: main
    inputs: { target: "{{input.target}}" }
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
      const c = nodes["wait-build"].data.conclusion;
      return { port: (c === "success" || c === "skipped" || c === "neutral") ? "done" : "bad" };
    on: { done: done, bad: bad }
  done: { type: end }
  bad: { type: end, status: failed }
```
