The node accepts the generic `sandbox` mapping `{ image, egress }`: the proxies the commands may reach, added to the workflow's `sandbox.egress`, see [sandbox egress](../../workflows.md#sandbox-egress). `run` takes a command list of the repository's [manifest](../../manifest.md).

## Pitfalls

- `fail` and `failed` differ: `fail` is the verdict of the commands (route it to an agent that fixes the cause), `failed` means the job itself broke.
- `output` keeps only the tail; a long log loses its beginning.
- It works on the only writable repository (else the only repository); with several writable ones, narrow the node's `workspace`.
- A repository without a manifest has empty `validate` and `setup` lists: the node passes with no output.
- Cycles `fix -> shell -> fix` need a `budget` on the fixing node, otherwise validation rejects the cycle.
- `interrupted`/`terminate`: the job is cancelled and the commands stopped.

## Example

```yaml
version: 1
name: check-example
workspace: { repo: acme/app, branch: bot/check }
defaults: { on: { failed: bad } }
nodes:
  check:
    type: shell
    run: validate
    timeout: 10m
    on: { pass: done, fail: bad }
  done: { type: end }
  bad: { type: end, status: failed }
```
