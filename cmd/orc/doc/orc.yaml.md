## Example

```yaml
listen: { http: "127.0.0.1:8080", grpc: "127.0.0.1:9090" }
data_dir: data
workflows_dir: workflows
manifests_dir: manifests
auth: { username: admin, password: "env:ORC_UI_PASSWORD" }
workers:
  - { id: laptop, token: "env:ORC_WORKER_TOKEN" }
plugins:
  jira: { ... }
  github: { ... }
proxies: { ... }
dbos: { poll_interval: 1s }
```

`/healthz` answers `ok` without authentication. The rules for both config files, the explanation of `proxies` and the troubleshooting list are in [configuration](../../configuration.md).
