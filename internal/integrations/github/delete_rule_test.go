package github

import (
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

func TestDeleteRule(t *testing.T) {
	rule := deleteRule([]string{"acme/*", "x/y"}, []string{"orc/*", "bot"})
	require.True(t, rule("acme/app", "orc/x"), "listed prefix")
	require.True(t, rule("ACME/app", "bot"), "listed name, repository case-insensitive")
	require.True(t, rule("x/y", "orc/a/b"))
	require.False(t, rule("acme/app", "main"), "a default branch not listed stays safe")
	require.False(t, rule("acme/app", "orc/"), "the prefix itself is not a branch")
	require.False(t, rule("acme/app", "orcx"))
	require.False(t, rule("other/app", "orc/x"), "repository outside repos")
	require.False(t, deleteRule([]string{"acme/*"}, nil)("acme/app", "orc/x"), "empty always fails")
	require.False(t, deleteRule(nil, []string{"orc/*"})("acme/app", "orc/x"))
}

func TestCheckDeleteBranches(t *testing.T) {
	require.NoError(t, checkDeleteBranches([]string{"bot/*", "orc/x/*", "release"}))
	require.NoError(t, checkDeleteBranches(nil))
	for _, bad := range []string{"", "*", "/*", "orc*", "a*/b", "a/*/b"} {
		require.ErrorIs(t, checkDeleteBranches([]string{bad}), core.ErrInvalidInput, bad)
	}
}
