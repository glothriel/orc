package main

import (
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/plugin"
)

func sk(name, body string) core.Skill {
	return core.Skill{Name: name, Files: map[string]string{"SKILL.md": body}}
}

func TestSkillCatalogSelect(t *testing.T) {
	own := map[string]core.Skill{"a": sk("a", "A"), "b": sk("b", "B")}
	plugins := map[string]plugin.Contribution{"acme": {Skills: map[string]core.Skill{"acme": sk("acme", "P")}}}
	c, err := newSkillCatalog(own, []string{"b"}, plugins)
	require.NoError(t, err)
	names, skills := c.Select([]string{"acme", "worker-only", "b"})
	require.Equal(t, []string{"acme", "b", "worker-only"}, names)
	require.Equal(t, []core.Skill{sk("acme", "P"), sk("b", "B")}, skills)
}

func TestSkillCatalogCollision(t *testing.T) {
	own := map[string]core.Skill{"acme": sk("acme", "A")}
	same := map[string]plugin.Contribution{"acme": {Skills: map[string]core.Skill{"acme": sk("acme", "A")}}}
	_, err := newSkillCatalog(own, nil, same)
	require.NoError(t, err)
	diff := map[string]plugin.Contribution{"acme": {Skills: map[string]core.Skill{"acme": sk("acme", "B")}}}
	_, err = newSkillCatalog(own, nil, diff)
	require.ErrorContains(t, err, `skill "acme" is defined twice`)
}
