package acp

import "orc/internal/core"

// builtinSkillLayouts maps an agent name (the agents.<name> key of worker.yaml)
// to where that agent loads project skills from, like builtinLimitClassifiers.
// Adding an agent kind is one entry.
//
// Directories come from the vendor docs (checked 2026-12):
//   - Claude Code reads project skills from .claude/skills only:
//     https://code.claude.com/docs/en/skills
//   - opencode reads .opencode/skills, .claude/skills and .agents/skills, from
//     the working directory upward: https://opencode.ai/docs/skills/
//
// The docs do not say whether the Claude ACP adapter loads project skills; this
// table is the one place to change if a check on a real agent shows otherwise.
func builtinSkillLayouts() map[string]core.SkillLayout {
	return map[string]core.SkillLayout{
		"claude": {
			WriteDir: ".claude/skills",
			ReadDirs: []string{".claude/skills"},
		},
		"opencode": {
			WriteDir: ".opencode/skills",
			ReadDirs: []string{".opencode/skills", ".claude/skills", ".agents/skills"},
		},
	}
}

// SkillLayoutOf returns the skill layout of the agent named name, and false
// when the agent has none.
func SkillLayoutOf(name string) (core.SkillLayout, bool) {
	l, ok := builtinSkillLayouts()[name]
	return l, ok
}
