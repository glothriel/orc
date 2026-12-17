## Example

```yaml
id: laptop
cp: { addr: "127.0.0.1:9090", token: "env:ORC_WORKER_TOKEN" }
root: ~/.orc
concurrency_pools: { heavy: 4, light: 10 }
git_url: "https://github.com/{repo}.git"
repos: [acme/api, acme/web]
agents:
  claude: { command: claude-agent-acp, args: [], env: {}, sandbox: { egress: { anthropic: {} } } }
sandbox:
  driver: host
  firecracker: { rootfs: ghcr.io/acme/orc-sandboxd:latest, vcpus: 2, memory_mib: 2048 }
```

The rules for both config files and the troubleshooting list are in [configuration](../../configuration.md); the drivers are explained in [sandboxes](../../setup/sandboxes.md).
