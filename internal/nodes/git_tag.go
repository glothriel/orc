package nodes

import (
	"context"

	"orc/internal/core"
)

// GitTag tags a commit of the remote and pushes the tag (worker job).
type GitTag struct{}

// NewGitTag returns the git.tag node type.
func NewGitTag() GitTag { return GitTag{} }

func gitTagDef() core.NodeDef {
	return core.NodeDef{
		Type:    "git.tag",
		Summary: "Tags a commit of the remote and pushes the tag. It fetches first, so a merge made after the workspace was prepared is tagged, and it ignores the workspace's branch and tree. A GitHub workflow on the pushed tag (a release, for example) does the rest; orc creates no release.",
		Where:   whereWorker,
		Keys: []core.Key{
			{Name: "name", Kind: core.KindString, Required: true, Templated: true, Meaning: "the tag name; must be valid for `git check-ref-format refs/tags/<name>`"},
			{Name: "target", Kind: core.KindString, Templated: true, Default: "head of the manifest base branch on the remote", Meaning: "the commit to tag: a branch of the remote, a tag or a commit sha"},
			{Name: "message", Kind: core.KindString, Templated: true, Meaning: "set: an annotated tag with this message; absent: a lightweight tag"},
		},
		Ports: []core.Port{
			{Name: PortDone, When: "the tag is pushed"},
			{Name: PortFailed, When: "the job could not run or the tag was refused"},
		},
		Outputs: []core.Field{
			{Name: "name", Type: "string", Meaning: "the tag name"},
			{Name: "sha", Type: "string", Meaning: "the tagged commit"},
			{Name: "repo", Type: "string", Meaning: "the repository"},
			{Name: "error", Type: "string", Meaning: "why the job failed, when it did"},
		},
		Prose: func() string { return gitTagProse },
	}
}

// Definition returns the definition of the git.tag node type.
func (GitTag) Definition() core.NodeDef { return gitTagDef() }

// Ports returns the declared ports.
func (GitTag) Ports(core.NodeSpec) []string { return portNames(gitTagDef()) }

// Validate checks name (required), target and message.
func (GitTag) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	return checkAttrs(spec, gitTagDef().Keys)
}

// Execute runs the git.tag job with name, target and message (templated).
func (GitTag) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	params := map[string]any{"name": spec.Attrs["name"]}
	for _, k := range []string{"target", "message"} {
		if v, ok := spec.Attrs[k]; ok {
			params[k] = v
		}
	}
	return runWorkerJob(ctx, x, spec, "git.tag", core.PoolLight, params, PortDone, PortFailed)
}

// OutputEffects reports the tag pushed.
func (GitTag) OutputEffects(output map[string]any) []core.Effect {
	name, _ := output["name"].(string)
	if name == "" {
		return nil
	}
	return []core.Effect{{Kind: core.EffectKindCommit, Label: "Tag " + name + " pushed"}}
}
