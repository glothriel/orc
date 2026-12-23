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

func TestJobConcurrencyPoolRoundTrip(t *testing.T) {
	got := fromPBJob(toPBJob(core.Job{ID: "j", ConcurrencyPool: "gpu_1"}))
	require.Equal(t, "gpu_1", got.ConcurrencyPool)
}

func TestRegisterConcurrencyPoolsRoundTrip(t *testing.T) {
	m, err := toPBRequest(core.WorkerMessage{Register: &core.WorkerInfo{ID: "w", ConcurrencyPools: []string{"heavy", "light"}}})
	require.NoError(t, err)
	got, err := fromPBRequest(m)
	require.NoError(t, err)
	require.Equal(t, []string{"heavy", "light"}, got.Register.ConcurrencyPools)
}

func TestJobCachesRoundTrip(t *testing.T) {
	in := map[string]string{"cargo": "~/.cargo/registry", "docker": "/var/lib/docker"}
	require.Equal(t, in, fromPBJob(toPBJob(core.Job{ID: "j", Caches: in})).Caches)
	require.Empty(t, fromPBJob(toPBJob(core.Job{ID: "j"})).Caches)
}

func TestJobOutcomeRoundTrip(t *testing.T) {
	require.Equal(t, core.WorkflowRunSuccess, fromPBJob(toPBJob(core.Job{ID: "j", Outcome: core.WorkflowRunSuccess})).Outcome)
	require.Empty(t, fromPBJob(toPBJob(core.Job{ID: "j"})).Outcome)
}
