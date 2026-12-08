# Sandbox proxies example

A command runs in a sandbox (a Firecracker microVM, or a plain process
with `driver: host`) and reaches git and the model APIs only through
the control plane: sandbox → edge gateway (sandbox token) → gRPC egress
tunnel → CP (real credentials) → GitHub / Anthropic / OpenAI.

```sh
make -C .. build              # or: go build -o bin/orc ./cmd/orc
images/firecracker/build.sh   # dev build only: runner image + sandbox-rootfs and sandbox-boot in ~/.orc/artifacts
                              # (driver: firecracker; a release binary pulls them, see docs/setup/sandboxes.md)

export ORC_EDGE_TOKEN=$(head -c16 /dev/urandom | xxd -p) ORC_UI_PASSWORD=x
GITHUB_TOKEN=$(gh auth token) ANTHROPIC_API_KEY=... OPENAI_API_KEY=... \
  bin/orc cp --config examples/sandbox/orc.yaml &
bin/orc sandbox run --config examples/sandbox/edge.yaml -- bash -s PiwikPRO/orc < examples/sandbox/accept.sh
```

`accept.sh` clones a private repository over `https://github.com/...`
(git's `insteadOf` sends it to the gateway), runs `docker run
hello-world` and calls both APIs. Without keys the APIs answer 401 for
the CP's placeholder key, which still shows the whole path works.

A Claude subscription token (`claude setup-token`) instead of an API key:

```yaml
proxies:
  anthropic:
    url: https://api.anthropic.com
    prepare: |
      req.headers["Authorization"] = "Bearer " + secret("env:CLAUDE_CODE_OAUTH_TOKEN");
      const beta = (req.headers["anthropic-beta"] || "").split(",").map(f => f.trim()).filter(Boolean);
      if (!beta.includes("oauth-2025-04-20")) beta.push("oauth-2025-04-20");
      req.headers["anthropic-beta"] = beta.join(",");
```

The VM has NAT to the internet (for `docker pull`): public repositories
and other hosts are reachable directly, private ones and the model APIs
need the CP's credentials.
