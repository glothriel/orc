# Setup: sandboxes

Agents, checks and git steps run in a sandbox: one per workflow instance,
created at its first agent or chat job and destroyed when the instance ends.
`sandbox.driver` in `edge.yaml` chooses where it lives. Internals:
[`ARCHITECTURE.md`](https://github.com/glothriel/orc/blob/master/ARCHITECTURE.md) (sandboxes).

| Driver | Isolation | Use |
|---|---|---|
| `host` (default) | none: processes of the edge's user, with its environment | local mode, `orc dev`, trusted work |
| `firecracker` | a microVM per sandbox in a runner container | untrusted agents, servers |
| bwrap / Landlock | planned (issue #1), not implemented | |

## Egress through the CP

A sandbox does not hold credentials. Its git and model API traffic goes
sandbox → edge gateway (a per-job token) → gRPC egress tunnel → CP (real
credentials) → GitHub / Anthropic / OpenAI. The CP's `egress:` section defines
the services; the edge's `sandbox.services` lists the ones its sandboxes may use:

```yaml
# orc.yaml (CP)
egress:
  anthropic: { url: https://api.anthropic.com, header: x-api-key, value_env: ANTHROPIC_API_KEY }
  git: { kind: git, push_branches: ["orc/*"] }   # needs the github section
```

```yaml
# edge.yaml
git_url: "https://github.com/{repo}.git"    # the default; the sandbox's git sends it to the gateway
sandbox:
  driver: firecracker
  services: [anthropic, git]
```

- `kind: git` uses the `github` section's token and allows only `github.repos`
  (or its own `repos`). It is read only unless the branch matches
  `push_branches` (names or `prefix/*`, never a bare `*`; keep default
  branches out). Agents and chats never get push rights; `git.push` does.
- `kind: http` (default) sets one credential header from `value_env`; extra
  `headers` and a `prefix` such as `"Bearer "` are possible.
- Grant tokens work only on the sandbox's own gateway; the CP's keys never
  reach the edge or the sandbox. Full keys: [`../configuration.md`](../configuration.md).
- With `host`, egress works too, but nothing stops a command from using the
  user's own git credentials or network.

## `host`

Nothing to set up. Optional `sandbox: { driver: host, services: [...] }`. Sandbox
directories live under `<root>/sandboxes`; an edge restart removes those left
by an earlier process.

Host requirements: as [`dev.md`](dev.md): `git`, the runner; no Docker,
`/dev/kvm`, user namespaces or root.

## `firecracker`

```yaml
sandbox:
  driver: firecracker
  services: [anthropic, git]
  firecracker:
    assets: ~/.orc/firecracker   # default
    image: orc-fc-runner         # default
    vcpus: 2                     # optional
    memory_mib: 2048             # optional
```

Build the assets once (needs `docker` and `go`, no root):

```sh
images/firecracker/build.sh [ASSETS_DIR]
```

It puts `firecracker` (`FC_VERSION`, default v1.18.0, x86_64) and the guest
kernel `vmlinux` into the assets directory, builds the Docker images
`orc-fc-runner` and `orc-fc-guest`, and writes the guest root filesystem
`rootfs.ext4` (`ROOTFS_SIZE`, default 6G). Re-run it to rebuild the rootfs.

Each sandbox is a Firecracker microVM inside a `docker run` of the runner
image with `--device /dev/kvm`, `--device /dev/net/tun` and `--cap-add
NET_ADMIN`; the edge reaches the VM only over vsock, and the gateway listens
only on sockets in a private directory. The VM has NAT for `docker pull`:
public hosts are reachable, private repositories and the model APIs need the
CP's credentials. An edge restart destroys the sandboxes (containers, disks,
sockets) and with them workspaces; the next job clones again.

Host requirements:

- OS: Linux, x86_64 (the build script fetches x86_64 binaries).
- `/dev/kvm` readable and writable by the user running the edge (KVM enabled;
  inside a VM, nested virtualization). `/dev/net/tun` present.
- `docker` and the user in the `docker` group; no root, no user namespaces.
- To build the assets: `go`, `curl`, `docker`.
- Disk: the rootfs (6G sparse by default, copied per sandbox with reflinks when
  the filesystem supports it) plus the worktrees under `root`.
- Memory and CPUs: `memory_mib` and `vcpus` per concurrent sandbox
  (`max_jobs` of the edge bounds the parallelism).

Try it without workflows: `examples/sandbox/` runs `orc sandbox run --config
edge.yaml -- <command>` (a command in a new sandbox with the egress services),
see its README.

## bwrap (planned)

A local driver confining commands to their sandbox's directory with
bubblewrap or Landlock is planned (#1); it is not selectable yet
(`driver` accepts only `host` and `firecracker`). It will need `bwrap` and
unprivileged user namespaces (`kernel.unprivileged_userns_clone`, no root).
