The `github` section of `orc.yaml` (control plane) gives orc a GitHub client for the `github.*` nodes, the event source (pull requests, issues, comments, reviews, CI) and, through the `github.token()` function of a [proxy](../../configuration.md#proxies) script, the token that sandboxes use for git. Without the section none of this is registered. All of it runs on the CP; workers never hold the token (see [configuration](../../configuration.md)).

## 1. Choose the credential

`token` and the App pair `app_id` + `private_key` are mutually exclusive; set exactly one credential. `app_id` and `private_key` are set together. Each is a [ref](../core.md#secret-refs) (`env:NAME`, `op:...`, `bwserve:...`) resolved when used, so a rotated value is picked up after the cache TTL.

| | Personal access token | GitHub App |
|---|---|---|
| Key | `token`: a ref to the token | `app_id` and `private_key`: refs to the App ID and the PEM private key |
| Acts as | the token's user | the App installation (short-lived tokens, refreshed by orc) |
| `bot_login` | set it to the token user's login | optional; defaults to `<app slug>[bot]` (looked up on first use) |
| `repos` | optional but recommended | required: the installation is found through the first entry |

Permissions (token scopes or App repository permissions):

- Contents: read and write (push branches, read `.orc/repo.yaml`).
- Pull requests: read and write (open, update, merge, review reading).
- Issues: read and write (issue comments, labels, search).
- Actions: read (workflow runs, to see CI results).

For a fine-grained token select the repositories orc works on; for a classic token the `repo` scope covers the first three.

### App setup

1. Create an App (Settings, Developer settings, GitHub Apps) with the permissions above; for webhooks also subscribe it to the events below (or use a repository webhook, step 3).
2. Generate a private key and install the App on the repositories.
3. Export the App ID (a positive number) and the private key (PEM, PKCS#1 or PKCS#8, used as given) in the CP's environment, and name the variables:

```
export GITHUB_APP_ID=123456
export GITHUB_APP_PRIVATE_KEY="$(cat private-key.pem)"   # or from your secret manager
```

```yaml
plugins:
  github:
    app_id: "env:GITHUB_APP_ID"
    private_key: "env:GITHUB_APP_PRIVATE_KEY"
```

orc reads these when it signs a token, not at start: a missing or empty value, a non-numeric ID or an unparsable key fails that use. Keep the key out of git.

### Commit identity

Commits made in a workspace use `git_identity` of worker.yaml (default `orc <orc@localhost>`). To attribute commits to an App's bot, set its noreply email, `<id>+<login>[bot]@users.noreply.github.com`, where `<login>` is the App's slug and `<id>` is the bot user's numeric id:

```
curl -s https://api.github.com/users/<login>%5Bbot%5D | jq .id
```

```yaml
git_identity:
  name: "<login>[bot]"
  email: "<id>+<login>[bot]@users.noreply.github.com"
```

`GIT_AUTHOR_NAME`, `GIT_AUTHOR_EMAIL`, `GIT_COMMITTER_NAME` and `GIT_COMMITTER_EMAIL` in the environment of a process override `git_identity`; orc sets none of them.

## 2. Configure orc.yaml

```yaml
plugins:
  github:
    token: "env:GITHUB_TOKEN"        # or: app_id + private_key (App)
    bot_login: orc-bot
    webhook_secret: "env:GITHUB_WEBHOOK_SECRET"
    repos: [acme/api, acme/web, acme/infra-*]  # see below
    poll_interval: 60s
    trusted:
      logins: [release-manager]       # always trusted
      permission: write               # default
```

The plugin contributes the nodes, events, tool, proxies and script function listed above. The nodes [`github.workflow_dispatch`](../nodes/github.workflow_dispatch.md) and [`github.workflow_run_logs`](../nodes/github.workflow_run_logs.md) need the `actions` permission of the token or App (`write` to dispatch, `read` to read logs). The event [`github.workflow_run_completed`](../events/github.workflow_run_completed.md) is read with `actions: read` and only for a GitHub workflow run a `wait` names. Every key of the section is in the [`orc.yaml` reference of the plugin](../config/orc.plugins.github.md).

### Sandbox access

Every job gets the proxy `github` for the workspace's own repositories: git fetch, and orc's push after an agent turn, with no `sandbox.access` entry. The proxy claims the hosts `github.com`, `api.github.com` and `raw.githubusercontent.com`, which the sandbox reaches through `HTTPS_PROXY` by their original URLs, so `git`, `curl`, `helm` and CLIs with embedded git libraries need no setup. The sandbox side rewrites ssh remotes (`git@github.com:`, `ssh://git@github.com/`) to `https://github.com/` and sets `CARGO_NET_GIT_FETCH_WITH_CLI`.

On `github.com` the CP side accepts the git smart HTTP paths (`info/refs`, `git-upload-pack`, `git-receive-pack`) with the plugin's token as `x-access-token`; the job's token never reaches GitHub. Any repository of the installation may be fetched without `read`, and `repos` does not limit a fetch; a push needs a granted pair and a repository inside `repos` (or the workspace's own), and pushes only `refs/heads/<branch>` or a granted tag. Any other GET or HEAD on `github.com` (a release download, a source archive, a public clone path) goes to GitHub without a credential; any other method is refused with 403. `api.github.com` and `raw.githubusercontent.com` get a bearer token.

With a GitHub App the token is narrowed and cached per repositories and permissions until shortly before it expires. By default (no `read`) a job reads every repository of the App's installation with `contents: read`, for git fetch and for the API and raw hosts. With `read` it covers only those repositories (bare names of the installation's account); `owner/*` is a whole-account fetch only, never a push, and a fetch of a repository outside them is refused; an owner the installation does not cover is refused naming it. `permissions` is passed to GitHub as given and is the only way to a write permission on a fetch, API or raw token. A personal access token cannot be narrowed, and on the API and raw hosts it allows only GET and HEAD.

More than the workspace's repositories is granted by `sandbox.access`; a push repository must be inside `repos`:

```yaml
sandbox:
  access:
    github:
      read: [acme/shared]      # owner/name or owner/*; fetch, API and raw reads
      push: [{ repo: acme/api, branch: docs-bot }]   # push of this branch
      permissions: { contents: read, issues: write }  # of the token, as given
```

`github/actions` takes `repo` (inside `repos`) and allows only the read-only requests for the job logs of that repository; the tool `github.workflow-run-logs` uses it, and `plugins.github: {}` in worker.yaml turns the tool on. `orc validate` rejects a literal repository outside `repos`; a templated one is checked when the job is dispatched.

Export the variables before starting orc, for example `export GITHUB_TOKEN=...` (an unset variable fails the use that needs it with `environment variable X is not set`; the CP still starts).

### Trusted authors

On a public repository anyone can comment, review or label. orc marks an
event's actor **untrusted** unless the login is in `github.trusted.logins`
(case-insensitive, no lookup) or has at least `github.trusted.permission` on
the repository (`read`, `triage`, `write`, `maintain` or `admin`; default
`write`, so collaborators with write access and above). Permissions are read
from the API and cached for 5 minutes; a failed lookup counts as untrusted for
that read. An invalid `permission` fails config load.

An untrusted event is still stored, but `author: humans` does not match it, so
it never wakes a `wait` or starts a workflow that filters that way. A filter
with an explicit login list (`author: [mallory]`) still matches by login, so
do not list people you do not trust. Without `author:` in `match`, untrusted
events are accepted: on public repositories always filter on `author: humans`.

## 3. Webhook (optional, faster events)

In the repository or organization settings, Webhooks, add:

- Payload URL: `https://<your-orc-host>/hooks/github`. The CP serves it on `listen.http`; GitHub must reach that address (a reverse proxy with TLS in front of it, or a tunnel for tests). The `/hooks/` path is not behind HTTP Basic; the signature protects it.
- Content type: `application/json`.
- Secret: the value `webhook_secret` refers to.
- Events: Pull requests, Pull request reviews, Pull request review comments, Issue comments, Issues, Workflow runs.

A delivery is answered `202` and queued; `401` means a bad or missing signature, or no `webhook_secret`.

## 4. What the poller covers without webhooks

Every `poll_interval` the CP searches the `repos` (`org:` or `repo:` qualifiers) for pull requests and issues updated since the last pass and lists recent workflow runs, then compares the changes with the stored state. So without any webhook orc sees new and changed pull requests, issues, comments, reviews, labels and CI results, up to one interval late. Webhooks only lower that delay; a missed delivery is caught by the next poll. A lower `poll_interval` costs API rate limit (the search endpoint allows few requests per minute).

## 5. Check it

```
bin/orc validate workflows/ --config orc.yaml
```

reads the repositories' manifests through the client and warns when a client or read fails. See [events](../events/README.md) for what `wait` and triggers receive and [troubleshooting](../../configuration.md#troubleshooting) when nothing arrives.
