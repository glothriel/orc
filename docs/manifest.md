# Repository manifests

A manifest sets the per-repository defaults orc uses (`description`, `base`,
`validate`, `setup`, `merge`, `rules`, `interfaces`). It lives in one of two
places.

## In the repository

`.orc/repo.yaml` on the default branch. This leaves a visible trace in the
repository.

## In the central config

To keep a repository free of any orc file, put its manifest in the
definitions directory:

```
<definitions_dir>/<manifests_dir>/<org>/<repo>.yaml
```

`manifests_dir` is an optional `orc.yaml` key, default `manifests`. It is
relative to `definitions_dir` and may not be absolute or contain `..`.
For `acme/shop`, with the default: `<definitions_dir>/manifests/acme/shop.yaml`.
The file has the same keys as `.orc/repo.yaml`; unknown keys are errors.

### Precedence

A central manifest **replaces** the repository's `.orc/repo.yaml` entirely;
the two are never merged. Without a central manifest the repository's own
file is used, and without that the empty manifest (every field gets its
default). A repository with no `.orc/` directory works fully from a central
manifest.

### When it is read

- On the CP, `repos.catalog`, `github.pr` and `github.merge` read the
  central file live at each call, like `.orc/repo.yaml`; no reload is needed.
  A missing directory or file means no central manifest.
- Every job gets the manifest text when it is dispatched, once, and keeps it
  for its whole life (and for chats started from it). Edges never read the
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
