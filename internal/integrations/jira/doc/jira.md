The `plugins.jira` section of `orc.yaml` (control plane) gives orc the nodes `jira.comment`, `jira.labels`, `jira.fields`, `jira.issue` and `jira.search`, an event source of Jira issues, the proxy `jira` and the capabilities `jira.read` and `jira.write`. It runs on the CP only. It is written for Jira Cloud (basic authentication with an e-mail and an API token, either kind; see [tokens and scopes](#tokens-and-scopes)).

## 1. Account and API token

1. Create (or pick) the account orc acts as. Give it browse and comment permission in the projects.
2. Create an API token for it (id.atlassian.com, Security, API tokens).
3. Find the account's id: open its profile; the URL ends in `/people/<accountId>`. This is `bot_account_id`.
4. Export the e-mail and the token, for example `JIRA_EMAIL` and `JIRA_TOKEN`, or keep them in a [secret store](opconnect.md).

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
```

Every key is in the [config reference](../config/orc.plugins.jira.md). Notes:

- `jql` is combined as `(<jql>) AND updated >= -Nm`, so do not add an `ORDER BY`.
- A comment carrying orc's marker is orc's whatever account wrote it, so `bot_account_id` is not the only bot test.

## Tokens and scopes

Two kinds of API token work:

- **A classic token** (no scopes): works on the site URL. Set only `base_url: https://acme.atlassian.net`. It needs no scopes; the account's permissions decide.
- **A token with scopes**: Jira Cloud accepts it only through the Atlassian API gateway, not on the site URL. Set `api_url` to `https://api.atlassian.com/ex/jira/<cloudId>` and keep `base_url` as the site, so links still point at Jira:

```yaml
plugins:
  jira:
    base_url: https://acme.atlassian.net
    api_url: https://api.atlassian.com/ex/jira/<cloudId>
```

Read the cloudId from `https://acme.atlassian.net/_worker/tenant_info` (the `cloudId` field of the JSON answer).

Scopes of a token with scopes:

| Scope | Needed for |
| --- | --- |
| `read:jira-user` | The credential check (`GET /myself`) before every search. Required because the check depends on it. |
| `read:jira-work` | The poller, `jira.search`, `jira.issue` (issues, comments, edit metadata), the capability `jira.read`. |
| `write:jira-work` | `jira.comment`, `jira.labels`, `jira.fields`, the capability `jira.write` (comments, labels, fields). |

## 3. Webhook (optional)

Jira's webhooks (Settings, System, WebHooks) have no signature, so orc uses a token in the URL:

`https://<your-orc-host>/hooks/jira/<value of webhook_token>`

Select the issue created/updated and comment created/updated events, with the same JQL filter. The CP serves `/hooks/` on `listen.http` without HTTP Basic. Without webhooks the poller finds issues updated since the last pass (with a 2 minute overlap), so events arrive up to `poll_interval` late.

## Failures

Searches (the poller, `jira.search`, and the `jira` proxy's `search/jql`) first check that the credentials authenticate (`GET /myself`). A success is cached for 5 minutes; a failure is checked again on the next call.

- **Credentials do not authenticate**: the search is not run and fails with `jira credentials do not authenticate (api_url ..., email ...)`, wrapping unauthorized. It names `api_url` and, for a token with scopes, the Atlassian API gateway. A `jira.*` node that searches fails with this text; through the proxy the search request fails with it. The poller logs `poll failed` at error level with `source` and `err` on the first failure and whenever the text changes, repeats it every 30 minutes while it lasts, and logs `poll recovered` at info level when a pass succeeds. A failing pass never advances the cursor.
- **Missing scope**: an answer of the Atlassian API gateway "Unauthorized; scope does not match" fails the call with `jira <METHOD> <path>: the token lacks a scope this call needs (...)`. The error names the method and path, not the scope; find it in the table above.
- **A JQL naming an invisible project**: a clause of `jql` that names a project the account cannot see gets Jira's 400, which surfaces as a poll failure or a node error.

See [events](../events/README.md#jira) for the event types and [troubleshooting](../../configuration.md#troubleshooting).

## 4. Agents, capabilities and the proxy

The jira plugin gives agents two [capabilities](../capabilities/README.md): [`jira.read`](../capabilities/jira.read.md) (search and read issues within a granted JQL scope) and [`jira.write`](../capabilities/jira.write.md) (comment, labels and fields of granted issues, with no `orc:*` labels). The nodes [`jira.issue`](../nodes/jira.issue.md), [`jira.search`](../nodes/jira.search.md), [`jira.labels`](../nodes/jira.labels.md) and [`jira.fields`](../nodes/jira.fields.md) do the same in a deterministic workflow.

The plugin also provides the [proxy](../../configuration.md#proxies) `jira`: the CP adds the credentials of `plugins.jira` and allows only the requests the tools use (search, an issue's read and edit, its comments and its edit metadata). Nothing is written in `proxies`. A worker opts in to the capabilities with an empty section:

```yaml
# worker.yaml
plugins:
  jira: {}
```

A worker with this section is rejected when it connects to a control plane without `plugins.jira`.

**Listing `jira` in `sandbox.proxies` exposes the allowed requests to the sandbox's commands and agent.** The tools' rules (the JQL scope, the granted issues, the `orc:*` labels, the field allow-list) live in the worker's tools, not in the proxy: a process that reaches the proxy can read any issue the account can see, comment on any issue and send `PUT` on every issue, which edits any field. Do not list it unless that is wanted; the capabilities do not need it.
