package core

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPushRefValid(t *testing.T) {
	require.True(t, PushRef{Repo: "a/b", Branch: "x"}.Valid())
	require.True(t, PushRef{Repo: "a/b", Tag: "v1"}.Valid())
	require.False(t, PushRef{Repo: "a/b"}.Valid())
	require.False(t, PushRef{Repo: "a/b", Branch: "x", Tag: "v1"}.Valid())
	require.False(t, PushRef{Branch: "x"}.Valid())
}
