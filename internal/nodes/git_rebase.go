package nodes

import (
	"context"

	"orc/internal/core"
)

// GitRebase puts the workspace branch's own work on top of a branch of the
// remote as one commit (worker job). After a conflict, resolved in the
// working tree, the same node runs again and continues the rebase.
type GitRebase struct{}

// NewGitRebase returns the git.rebase node type.
func NewGitRebase() GitRebase { return GitRebase{} }

func gitRebaseDef() core.NodeDef {
	return core.NodeDef{
		Type:    "git.rebase",
		Summary: "Squashes the branch's own work (commits and uncommitted changes) into one commit with `message` and rebases it onto `origin/<onto>`.",
		Where:   whereWorker,
		Keys: []core.Key{
			{Name: "onto", Kind: core.KindString, Required: true, Templated: true, Meaning: "branch of the remote to rebase onto, without `origin/`"},
			{Name: "message", Kind: core.KindString, Required: true, Templated: true, Meaning: "message of the one resulting commit"},
		},
		Ports: []core.Port{
			{Name: "up-to-date", When: "already one commit with this message on top of `onto`, or no own work (the branch is reset to `onto`); nothing rewritten"},
			{Name: "rebased", When: "the branch was rewritten and must be pushed with `force: true`"},
			{Name: "conflict", When: "the rebase stopped; the conflicted files are in the working tree and listed in `.orc/conflicts.md`"},
			{Name: PortFailed, When: "the job could not run, for example `origin/<onto>` does not exist"},
		},
		Outputs: []core.Field{
			{Name: "sha", Type: "string", Meaning: "the head"},
			{Name: "conflicts", Type: "list", Meaning: "the conflicted files, empty unless `conflict`"},
			{Name: "error", Type: "string", Meaning: "why the job failed, when it did"},
		},
		Prose: func() string { return gitRebaseProse },
	}
}

// Definition returns the definition of the git.rebase node type.
func (GitRebase) Definition() core.NodeDef { return gitRebaseDef() }

// Ports returns the declared ports.
func (GitRebase) Ports(core.NodeSpec) []string { return portNames(gitRebaseDef()) }

// Validate checks onto and message.
func (GitRebase) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	return checkAttrs(spec, gitRebaseDef().Keys)
}

// Execute runs the git.rebase job with onto and message (templated).
func (GitRebase) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	params := map[string]any{"onto": spec.Attrs["onto"], "message": spec.Attrs["message"]}
	return runWorkerJob(ctx, x, spec, "git.rebase", core.PoolLight, params, "rebased", PortFailed)
}
