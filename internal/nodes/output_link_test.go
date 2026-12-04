package nodes_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/nodes"
)

func TestOutputLinkKinds(t *testing.T) {
	key, l, ok := nodes.NewGitHubPR(nil, nil, nil, nil).OutputLink(core.NodeSpec{})
	require.True(t, ok)
	require.Equal(t, "url", key)
	require.Equal(t, core.Link{Label: "Pull request", System: "github", Kind: core.LinkKindPullRequest}, l)

	key, l, ok = nodes.NewGitHubComment(nil).OutputLink(core.NodeSpec{})
	require.True(t, ok)
	require.Equal(t, "url", key)
	require.Equal(t, core.Link{Label: "Comment", System: "github", Kind: core.LinkKindComment}, l)
}
