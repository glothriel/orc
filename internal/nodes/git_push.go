package nodes

import (
	"context"
	"fmt"

	"orc/internal/core"
)

// GitPush commits what is left in the workspace and pushes (worker job).
type GitPush struct{}

// NewGitPush returns the git.push node type.
func NewGitPush() GitPush { return GitPush{} }

func gitPushDef() core.NodeDef {
	return core.NodeDef{
		Type:    "git.push",
		Summary: "Commits what is left in the workspace's repository (when it is dirty or a merge is pending) and pushes its branch.",
		Where:   whereWorker,
		Keys: []core.Key{
			{Name: "message", Kind: core.KindString, Templated: true, Default: "`<node>#<number>`", Meaning: "commit message, used only if there is something to commit"},
			{Name: "force", Kind: core.KindBool, Templated: true, Default: "`false`", Meaning: "push with lease (`--force-with-lease`) instead of a plain push"},
		},
		Ports: []core.Port{
			{Name: PortDone, When: "the branch is pushed"},
			{Name: PortFailed, When: "the job could not run or the push was refused"},
		},
		Outputs: []core.Field{
			{Name: "sha", Type: "string", Meaning: "the pushed head"},
			{Name: "repo", Type: "string", Meaning: "the repository"},
			{Name: "branch", Type: "string", Meaning: "the pushed branch"},
			{Name: "error", Type: "string", Meaning: "why the job failed, when it did"},
		},
		Prose: func() string { return gitPushProse },
	}
}

// Definition returns the definition of the git.push node type.
func (GitPush) Definition() core.NodeDef { return gitPushDef() }

// Ports returns the declared ports.
func (GitPush) Ports(core.NodeSpec) []string { return portNames(gitPushDef()) }

// Validate checks message and force.
func (GitPush) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	return checkAttrs(spec, gitPushDef().Keys)
}

// Execute runs the git.push job; the commit message defaults to
// <node>#<number>; force pushes with lease (a branch rewritten by
// git.rebase).
func (GitPush) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	msg, ok := spec.Attrs["message"]
	if !ok {
		msg = fmt.Sprintf("%s#%d", x.Node, x.Number)
	}
	force, _ := spec.Attrs["force"].(bool)
	return runWorkerJob(ctx, x, spec, "git.push", core.PoolLight, map[string]any{"message": msg, "force": force}, PortDone, PortFailed)
}

// OutputEffects reports the commit and the branch pushed.
func (GitPush) OutputEffects(output map[string]any) []core.Effect {
	var effects []core.Effect
	if sha, _ := output["sha"].(string); sha != "" {
		if len(sha) > 7 {
			sha = sha[:7]
		}
		effects = append(effects, core.Effect{Kind: core.EffectKindCommit, Label: "Commit " + sha + " pushed"})
	}
	if branch, _ := output["branch"].(string); branch != "" {
		label := "Branch " + branch + " pushed"
		if repo, _ := output["repo"].(string); repo != "" {
			label = "Branch " + repo + ":" + branch + " pushed"
		}
		effects = append(effects, core.Effect{Kind: core.EffectKindBranch, Label: label})
	}
	return effects
}
