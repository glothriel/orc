```yaml
nodes:
  fix_ci:
    type: agent
    prompt: "CI failed. Read the logs, fix the cause."
    capabilities:
      github.workflow-run-logs:
        repo: "{{input.repo}}"
        runs: "{{nodes.ci.data.failed}}"
```

`{{nodes.ci.data.failed}}` is the `failed` list of a `github.pr_ci_failed` event kept by a node named `ci`; a value that is exactly one template keeps its type.

## The tool

`workflow_run_logs` takes three optional arguments: `run`, the URL or id of one granted GitHub workflow run, to read only that one; `job`, a job id or name, to read only that job; `failed_only`, to read only the failed jobs (conclusion `failure` or `timed_out`).

- The answer holds, for every job of the granted runs (successful ones too, unless `failed_only`), a heading `=== <workflow> / <job> ===` and its log. No selected job gives an empty answer.
- The answer is at most 1 MiB. The budget is split evenly between the jobs; a log over its share keeps its end, and a line says how many bytes of its start were cut.
- A `run` that is not granted, or whose URL belongs to another repository, is refused without any request. A granted run URL of another repository than `repo` fails the node through `failed` when the job starts.
- A missing GitHub workflow run or expired logs (404), a refusal (403) and a control plane without the proxy give a tool error with the reason.

## Proxy

The tool reads through the worker's tunnel to the CP, so it works with the `host` and `firecracker` sandbox drivers and the agent never holds a token. `plugins.github: {}` in worker.yaml offers the capability; without the key granting it fails as an unknown capability:

```yaml
# worker.yaml
plugins:
  github: {}
```

The reads go through the proxy `github-actions`, which the github plugin provides on the control plane (it needs `plugins.github` there, with a token that has `actions: read`). The worker sends each call with the capability's `repo`; the proxy allows only `GET` of a run's jobs and a job's logs of that repository, and only when it is inside `plugins.github.repos`. No hand-written proxy is needed.

A worker whose control plane lacks `plugins.github` is rejected when it connects. A 404 answer says the proxy is not configured on the control plane.
