The `plugins.webhook` section of `orc.yaml` (control plane) lets any HTTP caller wake a workflow run: a static page, a CI job elsewhere, a form. The caller needs no account in GitHub, Jira, Slack or Discord. The body it posts becomes the event `webhook.received`, which a `wait` ends on, an `interrupt` takes or a `trigger` starts a workflow run for. It runs on the CP only; there is no poller.

## 1. Configure orc.yaml

```yaml
plugins:
  webhook:
    endpoints: [approvals, deploy-done]
    max_body: 256KiB
    cors_origins: ["https://forms.acme.com"]
    secrets:
      deploy-done: "env:DEPLOY_DONE_SECRET"
```

Webhook is a [plugin](../../plugins.md). `webhook.received` is a valid event type only when `plugins.webhook` is configured; without it validation reports that the type is unknown and that the plugin is not configured.

Every key is in the [config reference](../config/orc.plugins.webhook.md). The `secrets` refs are [refs](../../configuration.md#secret-refs), resolved on each request; an endpoint without an entry is open.

## 2. URL and answers

`POST https://<your-orc-host>/hooks/webhook/<name>` with a JSON object as the body. The CP serves `/hooks/` on `listen.http` without HTTP Basic.

| Answer | When |
| --- | --- |
| 202 | the body was accepted |
| 204 | the answer to an OPTIONS preflight |
| 400 | invalid JSON, a body that is not an object, or an `Idempotency-Key` of more than 255 bytes |
| 401 | the endpoint has a secret and the signature is missing or wrong |
| 404 | an endpoint not in `endpoints` |
| 405 | a method other than POST and OPTIONS |
| 413 | a body over `max_body` |

**202 means accepted, not taken.** The answer is the same for a body that no wait is looking for, a wrong token or a stale one. An event that no waiting workflow run accepts, and that no `trigger` or `interrupt` of a workflow lists, is dropped: it is not stored, and it is not replayed to a wait that starts later. Post after the wait has started.

The event is [`webhook.received`](../events/webhook.received.md) with subject `webhook:<name>`, the top-level keys of the body as `data` plus `endpoint: <name>`, and no actor.

## 3. Dedupe

An event is stored once. Its dedupe key is `webhook:<name>:<Idempotency-Key>` when the request has the header (at most 255 bytes), else `webhook:<name>:<sha256 of the body>`. The collapse is permanent: an identical body is never a second event, so a caller that must post the same body again sends a different `Idempotency-Key` or a changing field. The key is scoped by endpoint: two endpoints never collapse each other's events.

## 4. CORS and text/plain

The body is read as JSON whatever its `Content-Type`, so a page can post `text/plain`, which a browser sends without a preflight.

With `cors_origins`, a request whose `Origin` is listed gets `Access-Control-Allow-Origin` on every answer, errors included, and an OPTIONS preflight gets 204 with the allowed method and headers. A request from another origin gets no CORS headers, so a browser refuses to read the answer. CORS protects only browsers: it stops no other caller.

## 5. Signature

With a secret for the endpoint, the caller sends `X-Orc-Signature: sha256=<hex>`, the HMAC-SHA256 of the raw body keyed with the secret. A missing or wrong one gets 401. A browser page cannot keep a secret, so use it for servers and CI jobs.

## 6. Example

The workflow mints a token for its round, hands the link to a person and waits for the post that carries it.

```yaml
version: 1
name: approval
trigger:
  on: github.issue_label_added
  match: { label: needs-approval }
nodes:
  mint:
    type: shell
    cmd: openssl rand -hex 16
    on: { pass: wait-answer, fail: done, failed: done }
  wait-answer:
    type: wait
    event:
      - type: webhook.received
        match: { endpoint: approvals, token: "{{nodes.mint.output}}" }
    timeout: 24h
    on: { webhook.received: done, timeout: done }
  done: { type: end }
```

The matching body is in `nodes.wait-answer.events`; `token` in `match` ties the post to this workflow run. A real workflow sends the link, with the token, to the approver first (a comment, a message). Check the exact form of `nodes.mint.output` (it keeps the commands' combined output) before relying on it as a token. See [wait](../nodes/wait.md).

## 7. Warnings

- **The token in a link is held by everyone with the link.** The token in `match` is the caller's only authority: whoever has it can wake the wait, and a link that is forwarded or logged lets a stranger answer. Use a token per round, hard to guess, and treat what the body says as input from an untrusted caller.
- **An endpoint without a secret is open.** Anyone who can reach `/hooks/webhook/<name>` can post to it. Without a signature only the token of the `match` protects the workflow.
- **A `trigger` or `interrupt` on `webhook.received` stores every body.** Whether an event is stored does not evaluate `match`: when a workflow lists the type in a `trigger` or an `interrupt`, every body that passes the checks above is added to the inbox, up to `max_body` each, and the inbox has no retention. Set a secret on the endpoints such a workflow uses, or prefer a `wait`, which stores only events a waiting workflow run accepts.

See [events](../events/README.md) and [troubleshooting](../../configuration.md#troubleshooting).
