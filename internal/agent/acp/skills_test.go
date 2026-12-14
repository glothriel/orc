package acp

import (
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

func TestSkillLayoutOf(t *testing.T) {
	tests := []struct {
		agent string
		want  core.SkillLayout
	}{
		{"claude", core.SkillLayout{WriteDir: ".claude/skills", ReadDirs: []string{".claude/skills"}}},
		{"opencode", core.SkillLayout{
			WriteDir: ".opencode/skills",
			ReadDirs: []string{".opencode/skills", ".claude/skills", ".agents/skills"},
		}},
	}
	for _, tc := range tests {
		t.Run(tc.agent, func(t *testing.T) {
			got, ok := SkillLayoutOf(tc.agent)
			require.True(t, ok)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestSkillLayoutOfUnknownAgent(t *testing.T) {
	for _, name := range []string{"codex", "nope", ""} {
		_, ok := SkillLayoutOf(name)
		require.False(t, ok, name)
	}
}
