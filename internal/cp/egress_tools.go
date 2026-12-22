package cp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"

	"orc/internal/core"
)

// WorkerTools tells which proxies the tool of a connected worker may call, as
// the worker reported them when it registered.
type WorkerTools interface {
	WorkerToolProxies(workerID, tool string) ([]string, bool)
}

// toolGate checks the tool calls that reach the egress.
type toolGate struct {
	jobs     core.JobStore
	workers  WorkerTools
	declared map[string][]string
}

// WithTools makes the egress serve tool calls: a call is served only for an
// unfinished job of the calling worker that was granted the tool with the
// parameters the call carries, and only to a proxy the tool declares.
// declared are the proxies of the tools the CP knows (by tool name); for
// other tools workers' registrations tell. Without it every tool call is
// refused.
func (e *Egress) WithTools(jobs core.JobStore, workers WorkerTools, declared map[string][]string) *Egress {
	e.tools = &toolGate{jobs: jobs, workers: workers, declared: declared}
	return e
}

var errToolRefused = errors.New("tool call refused")

func (g *toolGate) check(ctx context.Context, workerID, proxy string, access core.JobGrant) error {
	if g == nil {
		return fmt.Errorf("%w: tool calls are not served", errToolRefused)
	}
	job, err := g.jobs.Get(ctx, access.Job)
	if err != nil {
		if errors.Is(err, core.ErrNotFound) {
			return fmt.Errorf("%w: unknown job %q", errToolRefused, access.Job)
		}
		return fmt.Errorf("job %q: %w", access.Job, err)
	}
	if job.Result != nil {
		return fmt.Errorf("%w: job %q has finished", errToolRefused, access.Job)
	}
	if job.Worker != workerID {
		return fmt.Errorf("%w: job %q is not a job of this worker", errToolRefused, access.Job)
	}
	var p struct {
		Tools map[string]json.RawMessage `json:"tools"`
	}
	if err := json.Unmarshal(job.Params, &p); err != nil {
		return fmt.Errorf("%w: job %q has no readable tools: %w", errToolRefused, access.Job, err)
	}
	granted, ok := p.Tools[access.Tool]
	if !ok {
		return fmt.Errorf("%w: job %q was not granted the tool %q", errToolRefused, access.Job, access.Tool)
	}
	if !jsonEqual(granted, access.Access[proxy]) {
		return fmt.Errorf("%w: the parameters of the tool %q differ from the grant of job %q", errToolRefused, access.Tool, access.Job)
	}
	proxies, ok := g.declared[access.Tool]
	if !ok {
		proxies, ok = g.workers.WorkerToolProxies(workerID, access.Tool)
	}
	if !ok || !slices.Contains(proxies, proxy) {
		return fmt.Errorf("%w: the tool %q does not declare the proxy %q", errToolRefused, access.Tool, proxy)
	}
	return nil
}

// jsonEqual reports whether the granted parameters (JSON) and the settings
// of the call hold the same value.
func jsonEqual(granted json.RawMessage, settings map[string]any) bool {
	var g any
	if len(granted) > 0 {
		if err := json.Unmarshal(granted, &g); err != nil {
			return false
		}
	}
	if g == nil {
		g = map[string]any{}
	}
	// settings went through JSON on the wire; marshal to compare alike
	raw, err := json.Marshal(settings)
	if err != nil {
		return false
	}
	var s any
	if err := json.Unmarshal(raw, &s); err != nil {
		return false
	}
	return reflect.DeepEqual(g, s)
}
