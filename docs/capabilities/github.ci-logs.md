# github.ci-logs

Gives the agent the tool `ci_failed_logs`: the logs of the failed jobs of the failed GitHub workflow runs of its pull request.

| Parameter | Type | Required | Meaning |
| --- | --- | --- | --- |
| `repo` | string | yes | `owner/name` of the repository the GitHub workflow runs belong to |
| `runs` | list | no | the granted GitHub workflow runs: URLs, or objects with a `url` (the `failed` list of a [`github.pr_ci_failed`](../events.md) event) |

```yaml
nodes:
  fix_ci:
    type: agent
    prompt: "CI failed. Read the logs, fix the cause."
    capabilities:
      github.ci-logs:
        repo: "{{input.repo}}"
        runs: "{{nodes.ci.data.failed}}"
```

`{{nodes.ci.data.failed}}` is the `failed` list of a `github.pr_ci_failed` event kept by a node named `ci`; a value that is exactly one template keeps its type.

## The tool

`ci_failed_logs` takes an optional `run`: the URL or id of one granted GitHub workflow run, to read only that one.

- The answer holds, for every failed job (conclusion `failure` or `timed_out`) of the granted runs, a heading `=== <workflow> / <job> ===` and its log. A run without failed jobs gives an empty answer.
- The answer is at most 1 MiB. The budget is split evenly between the jobs; a log over its share keeps its end, and a line says how many bytes of its start were cut.
- A `run` that is not granted, or whose URL belongs to another repository, is refused without any request. A granted run URL of another repository than `repo` fails the node through `failed` when the job starts.
- A missing GitHub workflow run or expired logs (404), a refusal (403) and a control plane without the proxy give a tool error with the reason.

## Proxy

The tool reads through the edge's tunnel to the CP, so it works with the `host` and `firecracker` sandbox drivers and the agent never holds a token. `plugins.github: {}` in edge.yaml offers the capability; without the key granting it fails as an unknown capability:

```yaml
# edge.yaml
plugins:
  github: {}
```

The reads go through the proxy `github-actions`, which the github plugin provides on the control plane (it needs `plugins.github` there, with a token that has `actions: read`). The edge sends each call with the capability's `repo`; the proxy allows only `GET` of a run's jobs and a job's logs of that repository, and only when it is inside `plugins.github.repos`. No hand-written proxy is needed.

An edge whose control plane lacks `plugins.github` is rejected when it connects. A 404 answer says the proxy is not configured on the control plane.
