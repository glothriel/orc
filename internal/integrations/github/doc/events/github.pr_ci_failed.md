The `subject` is `github:<repo>#<number>`. The actor is a bot.

CI means the latest GitHub workflow run of each GitHub workflow on the head commit. The state is `pending` while a run has not completed; a failure (failed, timed out, failed to start) is reported only once **every** run has finished; cancelled, skipped and neutral runs are not failures. The first read of CI is a baseline. The poller also checks the GitHub workflow runs of open pull requests (the token needs `actions: read`); on a large `org/*` scope prefer webhooks.

The capability [`github.workflow-run-logs`](../capabilities/github.workflow-run-logs.md) gives an agent the logs of the `failed` runs (`failed_only`).
