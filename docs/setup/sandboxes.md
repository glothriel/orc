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

A sandbox does not hold credentials. Its git and model API traffic goes
sandbox → worker gateway (a per-job token) → gRPC egress tunnel → CP (real
credentials) → GitHub / Anthropic / OpenAI. The plugins provide the proxies
(`anthropic`, `openai`, `github`, `github-actions`, `jira`, `oci-<registry>`), each with a CP side and a
sandbox side, so a deployment writes no script for them; a job is granted the ones it needs
with `sandbox.egress` ([workflows](../workflows.md#sandbox-egress)):

```yaml
# orc.yaml (CP)
plugins:
  github: { token: "env:GITHUB_TOKEN", repos: [acme/*] }
  anthropic: { api_key: "env:ANTHROPIC_API_KEY" }
```

```yaml
# worker.yaml
git_url: "https://github.com/{repo}.git"    # the default; the sandbox's git sends it to the gateway
agents:
  claude: { command: claude-agent-acp, sandbox: { egress: { anthropic: {} } } }
sandbox:
  driver: firecracker
```

The plugins' sandbox sides are built in (base URL and key variables, git `insteadOf` rewrites). For a service no plugin covers, write a hand-written proxy: an entry of the CP's `proxies:` (`url`, a `prepare` script that reads `access.egress`) and of the worker's `sandbox.proxies` (an `env` script that declares the variables the sandbox gets). Its name must not be a plugin's:

```yaml
# worker.yaml
sandbox:
  proxies:
    - name: mistral
      env: |
        return { MISTRAL_API_URL: url, MISTRAL_API_KEY: token };
```

- Without `sandbox.egress` a job gets only the `github` proxy for the workspace's own repositories (fetch, and orc's push after an agent turn) and the tool server. The git proxy enforces the rules itself: smart HTTP paths only, pushes only to granted branches. Agents and chats never get push rights; `git.push` does.
- A hand-written proxy's `prepare` script decides what it allows.
- `env` is the only source of a sandbox's variables; the `url` it gets is the
  gateway's address in the sandbox and the `token` is the job's grant token.
- `port` on a `sandbox.proxies` entry (firecracker driver only, 1024 to 65535, unique) fixes the port the proxy listens on inside the sandbox; entries without one get automatic ports that skip the fixed ones. Use it when a file in the sandbox must name the address, as the `hosts.toml` of [OCI registries](../reference/plugins/oci.md).
- A grant names the gateways its job may use, and the gateway answers 403 to a token whose grant does not name it (a proxy with `token: none` is exempt). Every job gets the git host proxy and the tool server; a `shell` job also gets the `sandbox.egress` of its workflow and node, an agent or chat the `agents.<name>.sandbox.egress` too. Nothing is inherited from an earlier job. The `env` scripts of ungranted proxies do not run, so the sandbox gets no variables for them. `orc sandbox run --egress <name>` (repeatable) limits the proxies; without it all the worker's proxies are granted. `--repo <owner/name>` (repeatable) gives the command the workspace's repositories of a job, which the git host proxy serves without a `github.read` entry.
- Grant tokens work only on the sandbox's own gateway; the CP's keys never
  reach the worker or the sandbox. Full keys: [`../configuration.md`](../configuration.md).
- With `host`, the plugins' proxies get no gateway and no sandbox side, `sandbox.egress` is accepted but not enforced (the worker logs that once at start), and nothing stops a command from using the
  user's own git credentials or network.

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
NET_ADMIN`; the worker reaches the VM only over vsock, and the gateway listens
only on sockets in a private directory. The VM has NAT for `docker pull`:
public hosts are reachable, private repositories and the model APIs need the
CP's credentials.

### Plugin setup

At every grant, the worker runs the [plugin setup](../plugins.md#plugin-setup) of
each plugin granted one of its proxies. `sandbox.plugin_setup_timeout` (a Go
duration, default `2m`, not negative) bounds the commands of one plugin; a
failure or a timeout fails the job.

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
