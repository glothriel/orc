# Jira integration

The `plugins.jira` section of `orc.yaml` (control plane) gives orc the `jira.comment` node and an event source of Jira issues. It runs on the CP only. It is written for Jira Cloud (basic authentication with an e-mail and an API token).

## 1. Account and API token

1. Create (or pick) the account orc acts as. Give it browse and comment permission in the projects.
2. Create an API token for it (id.atlassian.com, Security, API tokens).
3. Find the account's id: open its profile; the URL ends in `/people/<accountId>`. This is `bot_account_id`.
4. Export the e-mail and the token, for example `JIRA_EMAIL` and `JIRA_TOKEN`, or keep them in a [secret store](secrets.md).

## 2. Configure orc.yaml

```yaml
plugins:
  jira:
    base_url: https://acme.atlassian.net
    email: "env:JIRA_EMAIL"
    token: "env:JIRA_TOKEN"
    bot_account_id: 5b10a2844c20165700ede21g
    webhook_token: "env:JIRA_WEBHOOK_TOKEN"
    jql: project in (SHOP, API) AND labels = orc
    poll_interval: 120s
    projects:
      SHOP: [acme/shop, acme/shop-web]
      API: [acme/api]
```

- `base_url` (required), `email` and `token` (required): the site and the credentials, [refs](../configuration.md#secret-refs) resolved on each request.
- `bot_account_id`: events by this account are marked as a bot's, so a `wait` does not wake on orc's own comments. Comments carrying orc's marker are orc's whatever account wrote them.
- `webhook_token`: a ref to a secret path token, resolved on each webhook; without it every webhook delivery gets 401.
- `jql`: restricts the issues orc follows. It is combined as `(<jql>) AND updated >= -Nm`, so do not add an `ORDER BY`.
- `poll_interval`: Go duration, default `120s`.

## 3. Webhook (optional)

Jira's webhooks (Settings, System, WebHooks) have no signature, so orc uses a token in the URL:

`https://<your-orc-host>/hooks/jira/<value of webhook_token>`

Select the issue created/updated and comment created/updated events, with the same JQL filter. The CP serves `/hooks/` on `listen.http` without HTTP Basic. Without webhooks the poller finds issues updated since the last pass (with a 2 minute overlap), so events arrive up to `poll_interval` late.

## 4. Projects

`repos.catalog` and the Jira workflows need to know which repositories a Jira project concerns. `plugins.jira.projects` maps a Jira project key to a list of repositories:

```yaml
plugins:
  jira:
    projects:
      SHOP: [acme/shop, acme/shop-web]
      API: [acme/api]
```

Each value is a list of `org/name` (or `org/*`) repositories; orc refuses to start on any other pattern. `repos.catalog` is available when a plugin with a git host (`plugins.github`) is configured too.

See [events](../events.md) for the event types and [troubleshooting](../configuration.md#troubleshooting).
