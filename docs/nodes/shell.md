# `shell`

Runs commands on an edge, in the workspace's repository: the manifest's `validate` or `setup` list, or one command of your own. The first non-zero exit stops the run.

## Keys

| Key | Type | Required / default | Templated | Meaning |
|---|---|---|---|---|
| `run` | `validate` or `setup` | exactly one of `run` and `cmd` | yes | which command list of the repository's [manifest](../manifest.md) to run |
| `cmd` | string | exactly one of `run` and `cmd` | yes | one shell command |
| `env` | mapping of name to string | none | values | environment variables added to every command the node runs; names starting with `ORC_` are rejected by `orc validate` |
| `sandbox` | mapping | none | no | `{ image, egress }`: the proxies the commands may reach, added to the workflow's `sandbox.egress`, see [sandbox egress](../workflows.md#sandbox-egress) |
| `timeout` | duration (`30s`, `10m`, `2h`, `14d`) | `30m` | no | the whole run, all commands together |

## Ports

`pass` (all exit 0), `fail` (a command failed or timed out) and `failed` (the job could not run).

## Output

`nodes.<id>`: `exit_code` (`-1` on timeout), `output` (the commands and their combined stdout and stderr, the last 20000 bytes), `error`.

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
