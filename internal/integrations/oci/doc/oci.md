A sandbox can pull and build from a private registry with no registry credential inside it. A [proxy](../../configuration.md#proxies) of the control plane (CP) fetches a bearer token with the `oci.token` function and adds it to each request; the sandbox reaches the proxy on a fixed port, and its container runtime is told to use that address as a mirror with a static `hosts.toml`.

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

## 3. A fixed port on the worker

The `hosts.toml` below names the proxy's address, so the port must not change between sandboxes. Fix it with `port` (firecracker driver only; 1024 to 65535, unique):

```yaml
sandbox:
  driver: firecracker
  proxies:
    - name: acr
      port: 5001
      token: none
      env: |
        return {};
```

`token: none` lets the proxy's gateway accept the container runtime's requests, which carry no token (it cannot send one from a static `hosts.toml`). Without it the gateway answers `401` to a request without a granted token. It needs `driver: firecracker`. The request is attributed to the sandbox's only current grant (with several grants, to an access with no job and no push rights); `Authorization` and `X-Api-Key` are still stripped before forwarding.

Without `port` the gateway port is automatic and differs per proxy and per worker setup.

## 4. `hosts.toml` in the sandbox

The sandbox's base image cannot ship this file (the host and port belong to your deployment). Put it in your own image, `FROM` the [`sandbox` image](../../setup/sandboxes.md), at `/etc/docker/certs.d/<registry host>/hosts.toml`:

```toml
# /etc/docker/certs.d/acme.azurecr.io/hosts.toml
server = "https://acme.azurecr.io"

[host."http://127.0.0.1:5001"]
  tools = ["pull", "resolve", "referrers"]
```

`127.0.0.1:5001` is the proxy of step 3 inside the sandbox; the gateway is plain HTTP, and the proxy talks TLS to the registry. The file has no header and no credential. `referrers` is needed because dockerd's referrers lookup otherwise goes to `server`, not to the mirror.

**Docker Hub** (proxy `dockerhub` of step 2, `port: 5002`, `token: none` in `sandbox.proxies`):

```toml
# /etc/docker/certs.d/docker.io/hosts.toml
server = "https://registry-1.docker.io"

[host."http://127.0.0.1:5002"]
  tools = ["pull", "resolve", "referrers"]
```

## The fallback pitfall

When the mirror in `hosts.toml` fails, containerd falls back to `server`, the registry itself, which the sandbox cannot authenticate to. The error you then see is the registry's `401 Unauthorized` (or a network error if the sandbox has no route), not the mirror's. When a pull fails with `401` for a repository the proxy should serve:

- Look at the CP: a `502` naming the proxy means the `prepare` script threw (an unset `secret`, a failing store, a realm that refused the credentials).
- A `refuse` of the script is a `403` on the mirror, which also ends in the fallback.
- Check three things:
  - the proxy is in the worker's `sandbox.proxies`, its `port` matches the `hosts.toml`, and it has `token: none`;
  - the directory under `certs.d` is the exact registry host as it appears in the image name;
  - the mirror entry in `hosts.toml` is the proxy's address, not the registry's, and its `tools` include `referrers`.
- A pull that downloads the layers and then fails on `.../referrers/...` against the registry itself means the mirror entry lacks `referrers`.

No registry credential is ever in the sandbox, so the fallback can never authenticate: for a private registry any `401` means the mirror path failed. A sandbox can have a route out, so for public images (Docker Hub) the fallback can succeed anonymously, bypassing the proxy, and a broken mirror can go unnoticed.
