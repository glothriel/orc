package wftest

import (
	"context"
	"encoding/json"
	"fmt"

	"orc/internal/core"
)

// fakeJobs is the core.JobDispatcher of a job fake: it answers from the
// behavior instead of sending the job to an edge.
type fakeJobs struct {
	typ      string
	behavior JobBehavior
	trace    *trace
}

func (f fakeJobs) Run(_ context.Context, _ core.Durable, req core.JobRequest) (core.JobResult, error) {
	params := map[string]any{}
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return core.JobResult{}, fmt.Errorf("job %s: params: %w", req.ID, err)
		}
	}
	c := Call{Node: req.Node, Number: req.Number, Type: f.typ, Kind: req.Kind, Params: params}
	f.trace.call(c)
	r := f.behavior(c)
	if r.Status == "" {
		r.Status = core.JobOK
		if r.Error != "" {
			r.Status = core.JobFailed
		}
	}
	return core.JobResult{Status: r.Status, Port: r.Port, Output: r.Output, Error: r.Error}, nil
}

func (fakeJobs) Cancel(context.Context, string) error { return nil }
