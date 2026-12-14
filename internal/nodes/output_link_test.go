package nodes_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/nodes"
)

func TestOutputLinkKinds(t *testing.T) {
	key, l, ok := nodes.NewGitHubPR(ghdef("github.pr"), nil, nil, nil, nil).OutputLink(core.NodeSpec{})
	require.True(t, ok)
	require.Equal(t, "url", key)
	require.Equal(t, core.Link{Label: "Pull request", System: "github", Kind: core.LinkKindPullRequest}, l)

	key, l, ok = nodes.NewGitHubComment(ghdef("github.comment"), nil).OutputLink(core.NodeSpec{})
	require.True(t, ok)
	require.Equal(t, "url", key)
	require.Equal(t, core.Link{Label: "Comment", System: "github", Kind: core.LinkKindComment}, l)
}

func TestOutputEffects(t *testing.T) {
	require.Equal(t, []core.Effect{
		{Kind: core.EffectKindCommit, Label: "Commit abcdef1 pushed"},
		{Kind: core.EffectKindBranch, Label: "Branch org/api:orc/x pushed"},
	}, nodes.NewGitPush().OutputEffects(map[string]any{"sha": "abcdef1234567", "repo": "org/api", "branch": "orc/x"}))
	require.Empty(t, nodes.NewGitPush().OutputEffects(map[string]any{}))
	require.Equal(t, []core.Effect{{Kind: core.EffectKindBranch, Label: "Branch org/api:orc/x deleted"}},
		nodes.NewGitHubBranchDelete(ghdef("github.branch.delete"), nil).OutputEffects(map[string]any{"repo": "org/api", "branch": "orc/x"}))
	require.Empty(t, nodes.NewGitHubBranchDelete(ghdef("github.branch.delete"), nil).OutputEffects(map[string]any{}))
}

func TestAgentOutputEffects(t *testing.T) {
	a := nodes.NewAgent(nil, "")
	require.Empty(t, a.OutputEffects(map[string]any{}))
	require.Equal(t, []core.Effect{{Kind: core.EffectKindIssue, Label: "Comment added to jira:K-1"}},
		a.OutputEffects(map[string]any{"effects": []any{map[string]any{"kind": "issue", "label": "Comment added to jira:K-1"}}}))
}
