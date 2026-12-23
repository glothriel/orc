# Setup: sandboxes

Agents, checks and git commands run in a sandbox: one per workflow run,
created at its first agent or chat job and destroyed when the workflow run ends.
`sandbox.driver` in `worker.yaml` chooses where it lives. Internals:
[`ARCHITECTURE.md`](https://github.com/glothriel/orc/blob/master/ARCHITECTURE.md) (sandboxes).

| Driver | Isolation | Use |
|---|---|---|
| `host` (default) | none: processes of the worker's user, with its environment | local mode, `orc dev`, trusted work |
| `firecracker` | a microVM per sandbox in a runner container | untrusted agents, servers |
| bwrap / Landlock | planned (issue #1), not implemented | |

## Proxies through the CP

A sandbox does not hold credentials. A tool in it reaches a private service by its original URL: the sandbox gets `HTTPS_PROXY`, which names the worker's **entrance**, and trusts a **sandbox CA** the worker made for it. For the hosts a granted proxy claims, the entrance decrypts the connection and sends each request through the gRPC egress tunnel to the CP, where the proxy checks it and adds the real credential. Every other host is tunnelled as raw TCP, not decrypted.

```
tool ── HTTPS_PROXY (CONNECT host:443, job token) ──▶ entrance (worker, in the sandbox)
  claimed and granted host: TLS ended with a leaf of the sandbox CA ──▶ egress tunnel ──▶ CP proxy ──▶ GitHub / Anthropic / ...
  any other host: raw TCP to a dial that refuses blocked addresses
```

The plugins provide the proxies (`anthropic`, `openai`, `github`, `github/actions`, `jira`, `oci/<registry>`), each with a CP side and a sandbox side, so a deployment writes no script for them; a job is granted the ones it needs with `sandbox.access` ([workflows](../workflows.md#sandbox-access)):

```yaml
# orc.yaml (CP)
plugins:
  github: { token: "env:GITHUB_TOKEN", repos: [acme/*] }
  anthropic: { api_key: "env:ANTHROPIC_API_KEY" }
```

```yaml
# worker.yaml
git_url: "https://github.com/{repo}.git"    # the default
agents:
  claude: { command: claude-agent-acp, sandbox: { access: { anthropic: {} } } }
sandbox:
  driver: firecracker
```

### Hosts

A proxy claims exact hosts: `github` owns `github.com`, `api.github.com` and `raw.githubusercontent.com`, `anthropic` owns `api.anthropic.com`, `openai` owns `api.openai.com`, `oci/<name>` the host of the registry's `url`. No wildcards, only port 443, and a host belongs to exactly one proxy: two claims fail at start, naming both owners. A claimed host that the job's grant does not include is tunnelled undecrypted and without a credential, so public reads (a public repository on github.com) work as without orc and anything private fails as it would without credentials. The proxy sees the original host in `Prepare` and as `req.host` in `prepare` scripts; a request whose `Host` differs from the `CONNECT` host gets 421. A refusal by a proxy is a 403 inside the connection, naming the proxy and the reason.

For a service no plugin covers, write a hand-written proxy: an entry of the CP's `proxies:` (`url`, a `prepare` script that reads `grant.access`) and of the worker's `sandbox.proxies` (`hosts` it claims and an `env` script returning constant variables, such as a dummy key). Its name must not be a plugin's:

```yaml
# worker.yaml
sandbox:
  proxies:
    - name: mistral
      hosts: [api.mistral.ai]
      env: |
        return { MISTRAL_API_KEY: "orc-sandbox" };
```

### Variables of a grant

Every grant sets `HTTPS_PROXY` and `https_proxy` (`http://orc:<token>@127.0.0.1:3128`, the job's token as the proxy password), `NO_PROXY` and `no_proxy` (`127.0.0.1,localhost,::1`, which covers the tool server), `NODE_USE_ENV_PROXY=1` (Node's `fetch` reads `HTTPS_PROXY` only with it), `ORC_CA_BUNDLE` (a file with the public CAs and the sandbox CA) and the variables tools with their own CA store read, all set to that bundle: `SSL_CERT_FILE`, `NODE_EXTRA_CA_CERTS`, `REQUESTS_CA_BUNDLE`, `CURL_CA_BUNDLE`, `GIT_SSL_CAINFO` and `CARGO_HTTP_CAINFO`. The sandbox CA is also in the system store. Its key stays in the worker's memory and never enters the sandbox or the CP; it is valid 7 days, and a woken sandbox gets a new one. The `env` of the granted proxies adds constant variables, usually dummy credentials (`ANTHROPIC_API_KEY`) so a client starts; the real key is added by the CP. `env` gets no parameters.

### Tokens

The entrance answers 407 to a request without a token, with a wrong or revoked one, and to a process left by a finished job, also while a later job runs. A **job's token** ends with the job. The **daemon token** belongs to dockerd: it is made with the sandbox, valid as long as the sandbox lives (it survives sleep, wake and a worker restart; it is readable in `/proc/cmdline`), and acts only for proxies that declare `Daemon` (the `oci` ones), only for hosts a running job is granted, with no job, push or settings. Any other host goes undecrypted and without a credential for dockerd.

### Without `sandbox.access`

A job gets the `github` proxy for the workspace's own repositories (fetch, and orc's push after an agent turn) and the tool server. The `github` proxy enforces the rules itself: smart HTTP paths only, pushes only to granted branches; agents and chats never get push rights, `git.push` does. A hand-written proxy's `prepare` script decides what it allows.

- A grant names the proxies its job may use. Every job gets the git host proxy and the tool server; a `shell` job also gets the `sandbox.access` of its workflow and node, an agent or chat the `agents.<name>.sandbox.access` too. Nothing is inherited from an earlier job. The `env` scripts of ungranted proxies do not run. `orc sandbox run --access <name>` (repeatable) limits the proxies; without it all the worker's proxies are granted. `--repo <owner/name>` (repeatable) gives the command the workspace's repositories of a job.
- Tokens work only on the sandbox's own entrance; the CP's keys never reach the worker or the sandbox. Full keys: [`../configuration.md`](../configuration.md).

### `blocked_cidrs`

`sandbox.blocked_cidrs` lists the CIDRs a sandbox must not reach. The default is loopback, private ranges (10/8, 172.16/12, 192.168/16, 100.64/10, fc00::/7) and link-local (169.254/16, including the cloud metadata address, and fe80::/10). The worker's dial unmaps IPv4-mapped addresses and checks the address of the connection it opens; loopback and unspecified addresses are refused always, also with `[]`. The firecracker runner enforces the IPv4 entries on the NAT outside the VM; the VM has no IPv6 route. Everything else on the internet stays reachable.

### Supported tools

`git` (including a large push), `curl`, `npm`, `uv`, `cargo` and `helm` work with no change: they read `HTTPS_PROXY` and a CA variable or the system store. A CLI with an embedded git library works when the library reads `HTTPS_PROXY` and the CA bundle (`ORC_CA_BUNDLE`), and not otherwise. Not supported: a tool that ignores `HTTPS_PROXY`, one that drops proxy credentials, one that pins certificates, WebSocket upgrades through a decrypted host and HTTP/2 on the decrypted side.

### Containers

A container gets nothing automatically. The job's token works only on this sandbox's entrance and ends with the job, so a build arg or a container environment is fine. For `docker build`, use the host network and pass the proxy as a build arg (the value comes from the job's environment; BuildKit keeps build args out of the image history and the cache key) and the bundle as a build secret:

```sh
docker build --network host \
  --build-arg HTTPS_PROXY --build-arg NO_PROXY \
  --secret id=ca,src="$ORC_CA_BUNDLE" .
```

```dockerfile
RUN --mount=type=secret,id=ca,target=/run/ca.pem \
    SSL_CERT_FILE=/run/ca.pem GIT_SSL_CAINFO=/run/ca.pem CARGO_HTTP_CAINFO=/run/ca.pem \
    uv sync          # or: cargo fetch
```

For `docker run`, use `--network host -e HTTPS_PROXY -e NO_PROXY -v "$ORC_CA_BUNDLE":/ca.pem:ro -e SSL_CERT_FILE=/ca.pem`. dockerd itself pulls from granted private registries with its daemon token; the `oci` plugin's [plugin setup](../reference/plugins/oci.md#plugin-setup) installs the CA for the host.

### `host` driver

With `host` there is no entrance and no CA: nothing is decrypted, a grant carries no proxy `env` (a dummy key would override the agent's own credentials), `sandbox.access` is accepted but not enforced (the worker logs that once at start), and nothing stops a command from using the user's own git credentials or network. `sandbox.proxies` entries are rejected with `host` at start, naming the entry, because their tools would reach the real host with a dummy key.

## `host`

Nothing to set up. Optional `sandbox: { driver: host, proxies: [...] }`. Sandbox
directories live under `<root>/sandboxes`; a worker restart removes those left
by an earlier process. Host sandboxes never sleep and do not count against
`sandbox.max_running`.

Host requirements: as [`dev.md`](dev.md): `git`, the agent; no Docker,
`/dev/kvm`, user namespaces or root.

## `firecracker`

```yaml
sandbox:
  driver: firecracker
  firecracker:
    rootfs: ghcr.io/glothriel/orc/sandbox-rootfs:v1.2.3   # default: the release's own
    boot: ghcr.io/glothriel/orc/sandbox-boot:v1.2.3       # default: the release's own
    runner: ghcr.io/glothriel/orc/sandbox-runner:v1.2.3   # default: the release's own
    cache: ~/.orc/artifacts                               # default
    vcpus: 2                     # optional
    memory_mib: 2048             # optional
```

orc publishes four packages per release, all tagged with the version:

| Package | What it is | Used by |
|---|---|---|
| `sandbox` | docker image: what the agents have in the VM (dockerd, git, node, the ACP agents) | your own image, `FROM` it |
| `sandbox-rootfs` | OCI artifact: the `sandbox` image as an ext4 file (zstd) | the worker: the VM's read-only root disk (`rootfs`) |
| `sandbox-boot` | OCI artifact: the kernel and the initrd (busybox, the init scripts, `orc-sandboxd`) | the worker: VM boot, one per orc version (`boot`) |
| `sandbox-runner` | docker image: the host side, one container per VM with the `firecracker` binary | the worker (`runner`) |

A release binary needs no build step: at start the worker pulls the rootfs and
boot artifacts from the registry
into the cache, by digest, and reuses them while the digest is unchanged. The
runner image (with the `firecracker` binary) is pulled by docker. The
artifacts are OCI artifacts, so any registry works.

A `dev` build (from source) uses `local:sandbox-rootfs`, `local:sandbox-boot` and the
runner `orc-sandbox-runner`, which `images/firecracker/build.sh [CACHE_DIR]` builds
into the cache (needs `docker` and `go`, no root; dev only).

### User, sudo and workspace

Agents, git and checks run as the user `orc` (1000:1000), not as root, with
passwordless `sudo` (for example `sudo apt-get install ...`). `orc` is in the
`docker` group, so `docker` works without sudo. The workspace is under
`/home/orc`, which lives on the writable disk (vdb) and survives sleeping.
`orc-sandboxd`, init and dockerd run as root.

A sandbox created before this change keeps its workspace in the old place
(`/root`, on its disk); release such sandboxes, or deploy while no workflow
run is active.

### Your own sandbox image

The rootfs is the filesystem the agents run in. To add tools, write a
Dockerfile `FROM ghcr.io/glothriel/orc/sandbox:<version>` (the same version
as the orc binary; a mismatch can break the contract below) and publish it
with the reusable workflow.

A derived image inherits the user. If you build the image any other way, keep
user 1000 with home `/home/orc`, the `docker` group (with `orc` in it) and the
sudo rule for `orc`. `orc-sandboxd` looks up uid 1000 at start and refuses to
start, with a message naming the missing user, if the image lacks it; there is
no fallback to root.

```yaml
# .github/workflows/sandbox.yml in your repository
on: {push: {branches: [main]}}
jobs:
  sandbox:
    permissions: {contents: read, packages: write}
    uses: glothriel/orc/.github/workflows/build-rootfs.yml@v1.2.3
    with:
      context: sandbox                                # directory with the Dockerfile
      ref: ghcr.io/acme/orc-sandbox-rootfs:latest     # artifact to push
```

Inputs: `context`, `ref`, `orc-ref` (the orc ref whose scripts are used; match
the version), `registry`. The secrets `registry-username` and
`registry-password` default to the actor and the workflow token (ghcr.io).
Then point the worker at it: `rootfs: ghcr.io/acme/orc-sandbox-rootfs:latest`.

Without a GitHub workflow, run the script yourself (needs `docker`, no root):

```sh
images/firecracker/build-rootfs.sh --push ghcr.io/acme/orc-sandbox-rootfs:latest sandbox/
images/firecracker/build-rootfs.sh --local mine sandbox/   # into the cache as local:mine
```

### Images

`sandbox.firecracker.images` adds named images next to `default` (`rootfs`):

```yaml
sandbox:
  firecracker:
    images:
      rust: ghcr.io/acme/orc-sandbox-rust:latest
      node: local:node
```

A workflow picks one with [`sandbox.image`](../workflows.md#sandbox-image).
All are pulled at start (`orc sandbox pull` prints `image <name>: <dir>` for each).
Workers register their image names, and a job goes only to a worker that has its
image; a worker without the image never gets it, and the job fails naming it
(`no worker has image "X"`, or `worker E has no image "X"` when the workspace or
sandbox fixes the worker). A worker on the `host` driver registers no images and
accepts any.

When the next job needs another image than the sandbox's current one, the
sandbox is switched: the VM stops without a snapshot, a hibernation snapshot is
dropped and the VM boots cold on the new root disk. The data disk stays, so
`/home/orc` and `/var/lib/docker` survive, while the overlay over the root
(`/usr`, `/etc`, packages) is cleared by the boot init and processes are lost.
The image is recorded per sandbox and survives sleep, wake and a worker restart.
A custom boot artifact must be rebuilt with the current init
(`images/firecracker/boot/init`).

### Registry credentials

Pulls use the docker config (`$DOCKER_CONFIG/config.json`, default
`~/.docker/config.json`) of the worker's user: `auths` entries from `docker
login` and credential helpers. For a private registry:

```json
{
  "auths": {"ghcr.io": {"auth": "<base64 of user:token>"}},
  "credHelpers": {"123456789.dkr.ecr.eu-west-1.amazonaws.com": "ecr-login"}
}
```

The token needs read access (`read:packages` for ghcr.io). The worker has no
credential keys of its own.

### Mirroring and `orc sandbox pull`

`orc sandbox pull --config worker.yaml` pulls both artifacts into the cache and
prints the cache directory and the two digests. Run it to warm the cache or to
check access before starting the worker. To run without access to ghcr.io,
mirror the images to your own registry:

1. Copy the artifacts, for example `oras copy
   ghcr.io/glothriel/orc/sandbox-rootfs:v1.2.3 registry.corp/orc/sandbox-rootfs:v1.2.3` (likewise
   `sandbox-boot`), and the runner with `docker pull`, `docker tag`, `docker push`
   (`sandbox-runner`).
2. Set `rootfs`, `boot` and `runner` to the mirrored references.

The `host` driver ignores these keys and logs a warning when they are set.

Each sandbox is a Firecracker microVM inside a `docker run` of the runner
image with `--device /dev/kvm`, `--device /dev/net/tun` and `--cap-add
NET_ADMIN`; the worker reaches the VM only over vsock. The VM has NAT: public hosts
are reachable except `blocked_cidrs`; private repositories and the model APIs
need the CP's credentials, which only the proxies add.

### Plugin setup

At every grant, the worker runs the [plugin setup](../plugins.md#plugin-setup) of
each plugin granted one of its proxies. `sandbox.plugin_setup_timeout` (a Go
duration, default `2m`, not negative) bounds the commands of one plugin; a
failure or a timeout fails the job.

### Caches

A cache disk is a sparse ext4 file that outlives a sandbox, so that a workflow's `sandbox.caches` ([syntax](../workflows.md#sandbox-caches)) start warm. The `firecracker` driver keeps a pool of them; the `host` driver ignores `sandbox.caches` and logs it once.

```yaml
# worker.yaml
sandbox:
  cache:
    size_gib: 20         # each disk, sparse
    max_total_gib: 200   # all disks of the pool, leased ones included
```

Both keys are needed. Without them there is no pool, and a job's caches run cold with a warning once.

**Pool.** The disks live in `<root>/cache-pool`, outside every sandbox directory, as `<name>.<id>.ext4` (`.idle` when not leased). Taking one is atomic: an idle disk of the name, else a new empty one within `size_gib`, `max_total_gib` and `min_free_disk`. A new disk evicts the least recently used idle disks to fit and never a leased one. If none can be had the sandbox runs cold for that name, with a `sandbox` event saying so; a job never waits for a disk and a disk is never shared.

**Limit.** A sandbox has at most 8 caches (Firecracker runs out of interrupts above about 15 extra drives), counted over every cache attached to it.

**Lifecycle.** The sandbox owner leases one disk per name when the sandbox is created and holds it through sleep, wake, hibernate, reboot and a worker restart; a `sandbox: parent` child shares the lease and releasing a child returns nothing. Each disk is its own drive after `vdb`, in the sorted order of names, mounted in the guest at `/cache/<name>`. The root of a disk belongs to uid 1000 (the build user), except for `/var/lib/docker`, which stays root's; `lost+found` is removed. An absolute path is bind-mounted at boot before dockerd, and for one under `/home/orc` the boot creates the missing parents for uid 1000. `~` and relative paths are bind-mounted by the worker on every job, after the worktrees exist and before the manifest's `setup`, and unmounted before a worktree is removed, so cleanup never deletes cached data. A cache added to an existing sandbox is attached by a cold restart.

**Release.** At the end of the workflow run the control plane's release job carries the run's final status. A disk goes back to the pool only if the run ended `success`:

1. If the status is not `success` (failed, terminated, interrupted or absent), the VM stops and every disk is discarded.
2. If a hibernation snapshot exists, every disk is discarded: the guest's memory is unknown.
3. Otherwise a sleeping sandbox wakes cold, taking a slot like any wake and waiting at most 5 minutes (a timeout discards).
4. The cleanup runs (for `/var/lib/docker`: containers, networks, volumes and dangling images are removed and verified, dockerd stops, and Docker's per-workload state on the disk is swept; layers, tagged images and the BuildKit cache stay).
5. The guest stops dockerd, reports the filled share of each disk's filesystem, unmounts every cache and syncs.
6. The VM stops. A disk filled above 80 % is discarded and logged with its name and share; the others return as idle.

Any failing step discards every disk. Nothing shrinks a cache, so the 80 % rule keeps a reused disk from growing until a build fails with no space left. `Destroy` discards the disks too. If the release job is lost (the worker was offline), the control plane tells a reconnecting worker to destroy the sandboxes it kept for finished workflow runs (`DestroyKept`), which discards their disks, so the pool's budget stays bounded.

After a worker restart the pool is recovered with the sandboxes: a disk with no lease, one both idle and leased, and one whose sandbox is gone are deleted.

**Security.** A disk's content is whatever earlier workflow runs wrote, so a cache can be poisoned: anything that can name a cache can plant files that a later run uses (a build script, a binary in `target/`, a Docker layer). There is no trust label; the name is the whole key. Give untrusted work (pull requests of forks, for example) other names or none. Only a successful workflow run returns a disk, the Docker cleanup removes containers, networks and volumes, and the home directory is not on a disk (no `.docker` credential or build secret is stored there). The disks are not encrypted.

**Disk costs.** A disk is sparse and takes space only as it fills, but a disk's full size counts against `max_total_gib`, and the disk guard counts it as growth when it is created. Plan `max_total_gib` as the most you will let caches take, `size_gib` per name times the names you expect to hold idle, plus the leased disks of running sandboxes. A returned disk is never smaller than what it held, and a disk filled above 80 % is dropped, so size a disk for 1.25 times its largest working set.

**Measurements (Azure).** To be filled by a human after the merge; nothing waits for it.

| Case | Cold | Warm | Disk used |
| --- | --- | --- | --- |
| | | | |

### Sleeping

A sandbox is awake while a job of its workflow run uses it and for
`sandbox.sleep_after` (default `5m`) after the last one; then it sleeps. Only
`workspace.release`, at the end of the workflow run, removes it.

- `sandbox.sleep_mode: stop` (default) stops the VM and keeps the writable disk
  (vdb): the workspace and everything on vdb survive. Processes are lost,
  including containers that were running; they must be started again.
- `sandbox.sleep_mode: hibernate` also writes a memory snapshot, so processes
  survive. The snapshot takes the VM's memory in disk space and is deleted on wake.
- The next job of the workflow run wakes the sandbox. Sending a chat message to
  an agent whose sandbox sleeps wakes it too (the web UI shows `waking sandbox`);
  reading a chat needs no VM.
- `sandbox.max_running` (default the size of the `heavy` concurrency pool) bounds the awake sandboxes. A job
  that needs a sleeping sandbox waits in a FIFO queue, with no timeout, until a
  sandbox's grace period ends or a workflow run is released; the job shows
  `waiting for a sandbox`. A full pool never puts a sandbox to sleep early.
- Sleeping sandboxes survive a worker restart: the worker stops leftover VMs and
  re-attaches a sandbox on first use. When a worker connects, the control plane
  compares the sandboxes it kept with its running workflow runs and tells it to
  destroy the others (orphan cleanup).
- Disk guard: creating a VM, waking one and writing a snapshot are declined
  when they would leave less free disk than `sandbox.min_free_disk` (default:
  the smaller of a tenth of the partition and `5GiB`). A declined wake or
  creation stays queued and retries every 30s, showing the reason; a hibernate
  that would leave too little becomes a stop.

Keys: [`../configuration.md`](../configuration.md).

Host requirements:

- OS: Linux, x86_64.
- `/dev/kvm` readable and writable by the user running the worker (KVM enabled;
  inside a VM, nested virtualization). `/dev/net/tun` present.
- `docker` and the user in the `docker` group; no root, no user namespaces.
- To build your own sandbox image: `docker` (a dev build also needs `go`).
- Disk: the cache (the rootfs is shrunk to its contents, about 1 GB for the
  default `sandbox-rootfs`, and shared read-only by all sandboxes), a sparse
  writable disk per sandbox, and the worktrees under `root`.
- Memory and CPUs: `memory_mib` and `vcpus` per concurrent sandbox
  (the `heavy` concurrency pool of the worker bounds the parallelism).

Try it without workflows: `examples/sandbox/` runs `orc sandbox run --config
worker.yaml -- <command>` (a command in a new sandbox with the proxies),
see its README.

## bwrap (planned)

A local driver confining commands to their sandbox's directory with
bubblewrap or Landlock is planned (#1); it is not selectable yet
(`driver` accepts only `host` and `firecracker`). It will need `bwrap` and
unprivileged user namespaces (`kernel.unprivileged_userns_clone`, no root).
