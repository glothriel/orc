A sandbox can pull and build from a private registry with no registry credential inside it. A [proxy](../../configuration.md#proxies) of the control plane (CP) fetches a bearer token with the `oci.token` function and adds it to each request; the sandbox reaches the registry by its own URL through `HTTPS_PROXY`, so `docker pull`, `helm` and `oras` need no mirror configuration.

## 1. Enable the plugin

```yaml
plugins:
  oci: {}
```

With no further keys the plugin provides `oci.token`; the registries below (`registries`, `watch`, `poll_interval`) add the proxies and the event `oci.tagged`. It contributes `oci.token({realm, service, path, username, password})`; the details (scope, cache, errors) are in [configuration](../../configuration.md#oci-registries-through-a-proxy).

## Registries of the plugin

`plugins.oci.registries` on the control plane provides one read-only proxy `oci/<name>` per registry, so no `prepare` script is needed. A name is lowercase letters, digits and `-`:

```yaml
plugins:
  oci:
    registries:
      acr:
        url: https://acme.azurecr.io
        username: env:ACR_USER
        password: op:ci/acr/password
```

The proxy answers `GET` and `HEAD` only; the token realm and service come from the registry's `401` challenge. A job reaches it with `sandbox.access: { oci/acr: {} }`; settings are rejected. A pull of a registry the job was not granted gets `403` naming `sandbox.access.oci/acr`.

On the worker, `plugins.oci.registries` maps each registry name to its `url` (`registries: {acr: {url: "https://acme.azurecr.io"}}`). The url is `https` on port 443, else the worker fails at start naming the registry. The registry's host belongs to the proxy `oci/<name>`: a process in a sandbox granted it reaches that host through `HTTPS_PROXY` with no variable, no port and no `hosts.toml`, and dockerd, which has its own token, may pull from it as long as a job is granted the proxy. The [plugin setup](#plugin-setup) makes dockerd trust the sandbox CA for the host. Two proxies claiming one host fail at start, naming both.

## Watching repositories

`watch` lists the repositories of a registry whose tags the control plane polls (`plugins.oci.poll_interval`, default 60s). `tags` is an optional list of globs; empty means every tag. Each new tag, or tag with a new digest, is the event [`oci.tagged`](../../reference/events/oci.tagged.md). The first poll of a repository is a baseline and fires nothing; a tag that moves fires again with `previous_digest`. Each poll reads one `HEAD` per matching tag and a repository with more than 200 matching tags fails, so narrow `tags`. The registry's `username` and `password` are used for the polls, as for the proxy.

```yaml
plugins:
  oci:
    poll_interval: 30s
    registries:
      acr:
        url: https://acme.azurecr.io
        username: env:ACR_USER
        password: op:ci/acr/password
        watch:
          - repository: team/app
            tags: ["v*"]
```

```yaml
wait-release:
  type: wait
  event:
    - type: oci.tagged
      match: { repository: team/app }
  timeout: 1h
  on: { oci.tagged: deploy, timeout: done }
```

`match` compares exactly (no globs) the data fields of the event (`registry`, `repository`, `tag`, `digest`, `media_type`), and also `subject`; a list of values matches any of them. Filter tags with the `tags` globs of `watch`, as above, and `match` the rest. The `subject` is `oci:<registry>/<repository>`. `media_type` is the manifest's, so it does not tell a Helm chart from an image.

## 2. The proxy on the CP (hand-written)

The registry answers an unauthenticated request with `401` and a `WWW-Authenticate: Bearer realm="...",service="..."` header; the realm and service are what `oci.token` needs. A token realm takes Basic credentials and returns a token for one repository. The script gets the token for the path of each request, so a pull of another repository gets its own token.

**Azure Container Registry** (token realm `https://<name>.azurecr.io/oauth2/token`, a service principal or a repository token as the credentials):

```yaml
proxies:
  acr:
    url: https://acme.azurecr.io
    prepare: |
      req.headers["Authorization"] = "Bearer " + oci.token({
        realm: "https://acme.azurecr.io/oauth2/token",
        service: "acme.azurecr.io",
        path: req.path,
        username: secret("env:ACR_USER"),
        password: secret("op:ci/acr/password"),
      });
```

**Docker Hub** (realm `https://auth.docker.io/token`, service `registry.docker.io`, upstream `https://registry-1.docker.io`; a username and an access token raise the pull limits):

```yaml
proxies:
  dockerhub:
    url: https://registry-1.docker.io
    prepare: |
      req.headers["Authorization"] = "Bearer " + oci.token({
        realm: "https://auth.docker.io/token",
        service: "registry.docker.io",
        path: req.path,
        username: secret("env:DOCKERHUB_USER"),
        password: secret("env:DOCKERHUB_TOKEN"),
      });
```

Refuse what the sandbox must not read, as for any proxy: `if (req.method !== "GET" && req.method !== "HEAD") refuse(req.method);`.

## 3. The hosts on the worker

A hand-written proxy has no `url` on the worker, so it claims its registry's host in `sandbox.proxies` (exact host, 443 only, one owner per host):

```yaml
sandbox:
  driver: firecracker
  proxies:
    - name: acr
      hosts: [acme.azurecr.io]
      env: |
        return {};
```

Nothing else is needed in the sandbox: no port, no token setting and no `hosts.toml`. A process granted the proxy reaches the host with the registry's own URL; the CP proxy adds the credential.

## Pitfalls

dockerd pulls through the entrance with its own daemon token, and only from a host that a running job is granted; the [plugin setup](#plugin-setup) of the plugin's `oci/<registry>` proxies installs the sandbox CA for the host. For a hand-written proxy, put the CA there yourself, for example in a `pluginSetup` of a [script plugin](../../plugins.md#plugin-setup). When a pull fails:

- `403` naming the proxy: the job was not granted it (`sandbox.access`), or the `prepare` script refused.
- `502` naming the proxy: look at the CP; the `prepare` script threw (an unset `secret`, a failing store, a realm that refused the credentials).
- A certificate error from dockerd: the CA is not in `/etc/docker/certs.d/<host>/ca.crt`.
- A `401` from the registry or a tunnelled connection: the host is not claimed by a proxy or not granted to the job, so it went undecrypted and without a credential. Check `hosts` or `url` against the host in the image name exactly.
- A tool in a container needs the [container recipe](../../setup/sandboxes.md#containers).
