# Sandbox proxies example

A command runs in a sandbox (a Firecracker microVM) and reaches git and the
model APIs only through the control plane: sandbox → `HTTPS_PROXY` (the
entrance of the worker, which decrypts the granted hosts) → gRPC egress
tunnel → CP (real credentials) → GitHub / Anthropic / OpenAI. The sandbox
holds dummy keys only. The `host` driver has no entrance.

```sh
make -C .. build              # or: go build -o bin/orc ./cmd/orc
images/firecracker/build.sh   # dev build only: runner image + sandbox-rootfs and sandbox-boot in ~/.orc/artifacts
                              # (driver: firecracker; a release binary pulls them, see docs/setup/sandboxes.md)

export ORC_WORKER_TOKEN=$(head -c16 /dev/urandom | xxd -p) ORC_UI_PASSWORD=x
GITHUB_TOKEN=$(gh auth token) ANTHROPIC_API_KEY=... OPENAI_API_KEY=... \
  bin/orc cp --config examples/sandbox/orc.yaml &
bin/orc sandbox run --config examples/sandbox/worker.yaml --repo acme/orc -- bash -s acme/orc < examples/sandbox/accept.sh
```

`accept.sh` clones a private repository over `https://github.com/...`
through `HTTPS_PROXY`, runs `docker run hello-world` and calls both
APIs. Without keys the APIs answer 401 for
the CP's placeholder key, which still shows the whole path works.

A Claude subscription token (`claude setup-token`) instead of an API key:
`plugins.anthropic: { oauth_token: "env:CLAUDE_CODE_OAUTH_TOKEN" }` in `orc.yaml`.

The proxies `anthropic`, `openai` and `github` are provided by the plugins;
`sandbox.access` (here on the agent in `worker.yaml`) grants them per job,
`orc sandbox run --access <name>` limits the grant.

The VM has NAT to the internet (for `docker pull`): public repositories
and other hosts are reachable directly, private ones and the model APIs
need the CP's credentials.
