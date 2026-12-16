# Repository manifests

A manifest sets the per-repository defaults orc uses. It lives in one of two
places. All keys are optional; an absent one gets its default.

| Key | Type | Meaning |
|---|---|---|
| `description` | string | What the repository is; default: the repository's GitHub description. |
| `base` | string | Branch work is based on and merged into; default: the repository's default branch. |
| `merge` | string | Method of `github.merge` when the node sets no `method`: `merge`, `squash` or `rebase`; default `squash`. Not checked when the manifest is parsed; GitHub rejects other values at merge time. |
| `rules` | string | Path of a rules file inside the repository (for example `AGENTS.md`) read from the branch and given to the `agent` node. |
| `setup` | list of strings | Commands run in a new worktree before work (for example `go mod download`); also what `shell` runs with `run: setup`. |
| `validate` | list of strings | Commands the `shell` node runs with `run: validate` (when it has no `cmd`). |
| `interfaces` | list of strings | Files or paths describing the repository's interfaces, for agents to read. |
| `skill_pool` | map of string to string | Skills of the repository: a skill name to its directory, relative to `.orc/`. Names are checked. |
| `skills` | list of strings | Names of the skills the repository selects from the skill pool. Names are checked. |
| `worker` | any | Reserved: accepted so a file can carry worker hints, but ignored (the value is not read). |

Any other key is an error. See [workflows](workflows.md) and the
[nodes](reference/nodes/README.md) that read it (`shell`, `github.merge`).

## Skills

`skill_pool` defines skills of the repository: each key is a skill name and
each value the directory of the skill (with its `SKILL.md`) relative to
`.orc/`. `skills` selects skills by name from the skill pool.

```yaml
skill_pool:
  release: skills/release
skills: [release]
```

## ORC_WORKSPACE

Commands of `setup`, `validate` and a `shell` node's `cmd`, and the agent
process with the commands it runs, have the environment variable
`ORC_WORKSPACE`: a directory holding **every** repository of the node's
workspace as `<org>__<repo>`, whether or not the repository has a branch. The
working directory of a command is still the repository's own worktree, so use
the variable to reach a sibling repository:

```yaml
validate:
  - go build ./...
  - diff -r api/schema "$ORC_WORKSPACE/org__specs/schema"
```

A workspace of one repository has the variable too, with that one repository
inside. With `workspace.mode: snapshot` a repository is a detached read-only
worktree of the sandbox's local branch: uncommitted edits of another worktree
are not in it (see [workflows](workflows.md)).

A `shell` node's `env` adds more variables to every command it runs (`setup`,
`validate`, `cmd`); the values are templated. `ORC_*` names are rejected, so
`ORC_WORKSPACE` is never overridden. A manifest command can use one with a
default for runs without it:

```yaml
# workflow: shell node with env: { BASE_REF: "{{ vars.base }}" }
validate:
  - git diff --stat "${BASE_REF:-origin/main}"
```

## In the repository

`.orc/repo.yaml` on the default branch. This leaves a visible trace in the
repository.

## In the central config

To keep a repository free of any orc file, put its manifest in the
workflows directory:

```
<workflows_dir>/<manifests_dir>/<org>/<repo>.yaml
```

`manifests_dir` is an optional `orc.yaml` key, default `manifests`. It is
relative to `workflows_dir` and may not be absolute or contain `..`.
For `acme/shop`, with the default: `<workflows_dir>/manifests/acme/shop.yaml`.
The file has the same keys as `.orc/repo.yaml`; unknown keys are errors.

### Precedence

A central manifest **replaces** the repository's `.orc/repo.yaml` entirely;
the two are never merged. Without a central manifest the repository's own
file is used, and without that the empty manifest (every field gets its
default). A repository with no `.orc/` directory works fully from a central
manifest.

### When it is read

- On the CP, `github.pr` and `github.merge` read the
  central file live at each call, like `.orc/repo.yaml`; no reload is needed.
  A missing directory or file means no central manifest.
- Every job gets the manifest text when it is dispatched, once, and keeps it
  for its whole life (and for chats started from it). Workers never read the
  config repo; they parse that text instead of `.orc/repo.yaml` for base,
  checks, git and agent rules. Editing the file affects new jobs, not running
  ones.

### Limits

`rules` still names a file **inside the repository** (for example
`AGENTS.md`); it is not resolved in the config repo. A repository that must
leave no trace should not set `rules`, or accept that file.

### Validation

`orc validate <dir>` parses every central manifest and reports errors as
`file:line: message`. With `--config orc.yaml` that configures `github`, it
also warns for a repository that has both a central manifest and a
`.orc/repo.yaml` (the central one wins, the repository file is ignored). A
failed GitHub read or client is a warning, not an error. `validate <file>`
does not check manifests.
