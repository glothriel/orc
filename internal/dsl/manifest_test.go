package dsl_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/dsl"
)

func TestParseManifest(t *testing.T) {
	m, err := dsl.ParseManifest([]byte("description: API\nbase: develop\nmerge: squash\nrules: .orc/rules.md\nsetup: [make deps]\nvalidate: [make lint, make test]\ninterfaces: [api.yaml]\nworker: { labels: [docker] }\n"))
	require.NoError(t, err)
	require.Equal(t, core.RepoManifest{Description: "API", Base: "develop", Merge: "squash", Rules: ".orc/rules.md",
		Setup: []string{"make deps"}, Validate: []string{"make lint", "make test"}, Interfaces: []string{"api.yaml"}}, m)
	m, err = dsl.ParseManifest([]byte("validate: [true]\n"))
	require.NoError(t, err)
	require.Empty(t, m.Base, "no base: the readers fill the default branch")
	m, err = dsl.ParseManifest([]byte("skill_pool: {release: skills/release}\nskills: [release]\n"))
	require.NoError(t, err)
	require.Equal(t, map[string]string{"release": "skills/release"}, m.SkillPool)
	require.Equal(t, []string{"release"}, m.Skills)
	_, err = dsl.ParseManifest([]byte("skill_pool: {Bad Name: x}\n"))
	require.ErrorContains(t, err, "invalid skill name")
	_, err = dsl.ParseManifest([]byte("skills: [\"../x\"]\n"))
	require.ErrorContains(t, err, "invalid skill name")
	_, err = dsl.ParseManifest([]byte("colour: blue\n"))
	require.ErrorContains(t, err, "colour")
}

func TestManifestOldProcessKeyIsUnknown(t *testing.T) {
	_, err := dsl.ParseManifest([]byte("edge: { labels: [docker] }\n"))
	require.ErrorContains(t, err, `unknown field "edge"`)
	require.NotContains(t, err.Error(), "worker")
}
