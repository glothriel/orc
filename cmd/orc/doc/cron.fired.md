A workflow with `trigger.cron` starts a workflow run at each fire of the
expression. This is not a recorded event and no `wait` or `trigger.on` can
take it (`cron.fired` is not an event type for them); it is the shape of
`input.event`.

`input.subject` is `cron:<workflow>`. The workflow run id is
`<workflow>/cron:<workflow>/<8 hex of sha256(scheduled_at)>`, so several
control plane instances start one workflow run per fire. A schedule applies
after a control plane restart when it changed.
