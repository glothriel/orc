package core

import "context"

// SkillLoad is what a SkillLoader needs to put the skills of one agent job
// in place.
type SkillLoad struct {
	Layout    SkillLayout
	Dir       string
	Workspace WorkspaceDir
	JobID     string
	// Names and Skills are the selection and the skills the job carries.
	Names  []string
	Skills []Skill
}

// SkillLoader puts the selected skills of an agent job in place, through the
// job's exec, and returns the cleanup that removes them. It changes nothing
// when no skill is selected.
type SkillLoader interface {
	Load(ctx context.Context, exec Exec, load SkillLoad) (cleanup func(context.Context) error, err error)
}
