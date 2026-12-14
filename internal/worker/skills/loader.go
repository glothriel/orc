package skills

import (
	"context"

	"orc/internal/core"
)

// Loader is the core.SkillLoader of a worker: it adds the worker's pool and
// selection to what a job carries.
type Loader struct {
	Pool  map[string]core.Skill
	Names []string
}

// Load resolves and applies the skills of one job.
func (l Loader) Load(ctx context.Context, exec core.Exec, load core.SkillLoad) (func(context.Context) error, error) {
	plan, err := Resolve(ctx, exec, Input{Layout: load.Layout, Dir: load.Dir, Workspace: load.Workspace, JobID: load.JobID,
		JobNames: load.Names, JobSkills: load.Skills, WorkerPool: l.Pool, WorkerNames: l.Names})
	if err != nil {
		return nil, err
	}
	return plan.Apply(ctx, exec)
}
