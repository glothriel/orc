# Skills

A skill is a directory with a `SKILL.md` and text files beside it, which an
agent loads on demand. Selecting a skill means the agent loads it: a skill that
cannot be loaded fails the job.

## Layers and pools

A skill is selected by name (`skills`) and found in the skill pool. Selection
and pool come from several layers; the effective selection of a job is the
union of them.

| Layer | Pool (`skill_pool`) | Selection (`skills`) |
| --- | --- | --- |
| orc.yaml (control plane) | yes | yes |
| Plugins | yes | no |
| worker.yaml | yes | yes |
| `.orc/repo.yaml` | yes, paths relative to `.orc/` | yes |
| Workflows and `agent` nodes | no | yes |
| Repository skill directories | `.claude/skills`, `.opencode/skills` | no |

The control plane sends the selected skills of orc.yaml, plugins and the
workflow with the job; the worker adds its own and those of the repositories the
workflow run works on a branch. A name defined in two layers with different
files is an error; identical files count once.

## Skill format by agent kind

| Agent | Loads from | Worker writes copies to | Format |
| --- | --- | --- | --- |
| `claude` | `.claude/skills` | `.claude/skills` | copied, or loaded natively when the repository has it there |
| `opencode` | `.opencode/skills`, `.claude/skills`, `.agents/skills` | `.opencode/skills` | copied, or loaded natively from any of those directories |

An agent kind without an entry (such as `codex`) cannot load skills: a job that
selects any ends as failed. Before the agent opens, the worker copies the selected
skills it does not load natively into the working directory; after the job it
removes the copies. A job that selects no skill changes nothing.

### Missing description

A skill from the repository's skill directories may lack a `description`.
Claude Code then uses the first non-empty line of the content
(code.claude.com/docs/en/skills). opencode loads such a skill but does not
advertise it to the model (opencode.ai/docs/skills), so the model rarely uses
it: give every skill a description.

## Errors

The job ends as failed, with the message, when:

- a selected name has no source in any layer;
- two sources of a name have different files;
- a skill is malformed (no `SKILL.md`, a binary file, a path leaving its directory);
- the agent has no skill layout;
- a copy's target exists, is not another job's copy and has different files.

## Copies and the git exclude file

Before an agent turn the worker copies the selected skills that the agent does
not load natively into the working directory. Each copy holds a marker file
naming the job. In a worktree the worker also adds `/<write dir>/<name>/` to the
clone's `info/exclude`, so a commit never takes a copy, and the cleanup after
the job removes the copies and exactly the lines it added.

If the worker process crashes, the cleanup does not run. The copies and lines it
left are bounded by the number of skill names and are harmless: the next job
replaces a marked copy of another job, and an exclude line for a skill that is
not there ignores nothing.
