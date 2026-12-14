The `subject` is `github:<repo>/actions/runs/<run_id>`. The actor is a bot.

The event is emitted once per attempt (dedupe key `<repo>/<run_id>/<attempt>`); a re-run is a new attempt and gives a second event. A run that is already completed when orc first reads it gives the event at once. `conclusion` is GitHub's: `success`, `failure`, `cancelled`, `timed_out`, `skipped`, `neutral`, `action_required`, `stale` or `startup_failure`; a failed run is an event, not an error.

orc reads only the runs that a `wait` names: the `match` of the entry must have `repo` (inside `plugins.github.repos`) and `run_id` (the number, as `nodes.<dispatch>.run_id`). Only a run that a `github.workflow_dispatch` node of orc started, or whose id a workflow run otherwise knows, is covered. Runs orc did not start (a push, a pull request, another person's dispatch) are not supported: no event is emitted for them without a `wait` naming them, and no `match` selects them by repository or branch. The poller needs `actions: read`; the webhook event "Workflow runs" only makes the event faster.

```yaml
wait-build:
  type: wait
  event:
    - type: github.workflow_run_completed
      match: { repo: "{{nodes.build.repo}}", run_id: "{{nodes.build.run_id}}" }
  timeout: 30m
  on: { github.workflow_run_completed: check, timeout: bad }
```
