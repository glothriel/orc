package grpctransport

import (
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

func TestJobImageRoundTrip(t *testing.T) {
	for _, img := range []string{"", "default", "big"} {
		got := fromPBJob(toPBJob(core.Job{ID: "j", Image: img}))
		require.Equal(t, img, got.Image)
	}
}

func TestJobSkillsRoundTrip(t *testing.T) {
	in := core.Job{ID: "j", SkillNames: []string{"a", "b"},
		Skills: []core.Skill{{Name: "a", Files: map[string]string{"SKILL.md": "x", "d/f.txt": "y"}}}}
	got := fromPBJob(toPBJob(in))
	require.Equal(t, in.SkillNames, got.SkillNames)
	require.Equal(t, in.Skills, got.Skills)
	require.Empty(t, fromPBJob(toPBJob(core.Job{ID: "j"})).Skills)
}
