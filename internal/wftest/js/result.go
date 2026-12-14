package js

import (
	"fmt"
	"strings"

	"github.com/dop251/goja"

	"orc/internal/wftest"
)

// sessionState is one runWorkflow: its session and the result object, whose
// fields read the session's state as of the last clock advance.
type sessionState struct {
	b    *Bindings
	sess *wftest.Session
	res  *wftest.Result
	// stalledRead is set when the test read `stalled`.
	stalledRead bool
}

// changed drops the cached result after the session moved.
func (s *sessionState) changed() {
	s.res = nil
	s.stalledRead = false
}

func (s *sessionState) result() wftest.Result {
	if s.res == nil {
		r, err := s.sess.Result()
		if err != nil {
			s.b.throw(err)
		}
		s.res = &r
	}
	return *s.res
}

// check fails the test for a problem of the test itself (a node without a
// fake, a port the node lacks, the step limit) or an error a behavior threw.
func (s *sessionState) check() error {
	s.b.mu.Lock()
	berr := s.b.behaviorErr
	s.b.mu.Unlock()
	if berr != nil {
		return berr
	}
	return s.result().Err()
}

// stalledUnread describes a workflow run that did not finish and whose
// `stalled` the test never read.
func (s *sessionState) stalledUnread() (msg string, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("%v", p)
		}
	}()
	r := s.result()
	if r.Stalled == nil || s.stalledRead {
		return "", nil
	}
	st := r.Stalled
	if st.Node == "" {
		return fmt.Sprintf("workflow run %s did not finish and nothing is left to run (assert on result.stalled to accept it)", r.Workflow), nil
	}
	return fmt.Sprintf("workflow run %s stalled at node %s #%d waiting for %s (assert on result.stalled, or emit an event or advance the clock)",
		r.Workflow, st.Node, st.Number, strings.Join(st.Events, ", ")), nil
}

func nodeRunsMap(rs []wftest.NodeRunResult) []any {
	out := make([]any, 0, len(rs))
	for _, nr := range rs {
		out = append(out, map[string]any{"node": nr.Node, "number": nr.Number, "port": nr.Port,
			"output": nr.Output, "error": nr.Error, "params": nr.Params})
	}
	return out
}

func runMap(r wftest.RunResult) map[string]any {
	return map[string]any{"workflow": r.Workflow, "status": string(r.Status), "failure": r.Failure, "error": r.Error,
		"output": r.Output, "vars": r.Vars, "nodeRuns": nodeRunsMap(r.NodeRuns)}
}

func callMap(c wftest.Call) map[string]any {
	return map[string]any{"node": c.Node, "number": c.Number, "type": c.Type, "kind": c.Kind, "params": c.Params,
		"input": c.Input, "vars": c.Vars, "outputs": c.Outputs}
}

// object builds the result object of runWorkflow.
func (s *sessionState) object() *goja.Object {
	b := s.b
	rt := b.rt
	o := rt.NewObject()
	getter := func(name string, f func(r wftest.Result) any) {
		g := rt.ToValue(func(goja.FunctionCall) goja.Value { return b.toJS(f(s.result())) })
		if err := o.DefineAccessorProperty(name, g, nil, goja.FLAG_FALSE, goja.FLAG_TRUE); err != nil {
			b.throw(err)
		}
	}
	getter("status", func(r wftest.Result) any { return string(r.Status) })
	getter("failure", func(r wftest.Result) any { return r.Failure })
	getter("error", func(r wftest.Result) any { return r.Error })
	getter("vars", func(r wftest.Result) any { return r.Vars })
	getter("nodeRuns", func(r wftest.Result) any { return nodeRunsMap(r.NodeRuns) })
	getter("emitted", func(r wftest.Result) any {
		if r.Emitted == nil {
			return []any{}
		}
		return r.Emitted
	})
	getter("children", func(r wftest.Result) any {
		out := make([]any, 0, len(r.Children))
		for _, c := range r.Children {
			out = append(out, runMap(c))
		}
		return out
	})
	getter("stalled", func(r wftest.Result) any {
		s.stalledRead = true
		if r.Stalled == nil {
			return nil
		}
		ev := r.Stalled.Events
		if ev == nil {
			ev = []string{}
		}
		return map[string]any{"workflowRun": r.Stalled.WorkflowRun, "node": r.Stalled.Node,
			"number": r.Stalled.Number, "events": ev}
	})
	methods := map[string]func(goja.FunctionCall) goja.Value{
		"path": func(goja.FunctionCall) goja.Value {
			out := []any{}
			for _, nr := range s.result().NodeRuns {
				out = append(out, nr.Node)
			}
			return b.toJS(out)
		},
		"visited": func(c goja.FunctionCall) goja.Value {
			return rt.ToValue(s.count(c.Argument(0).String()) > 0)
		},
		"count": func(c goja.FunctionCall) goja.Value {
			return rt.ToValue(s.count(c.Argument(0).String()))
		},
		"output": func(c goja.FunctionCall) goja.Value {
			node := c.Argument(0).String()
			want := 0
			if n := c.Argument(1); !goja.IsUndefined(n) {
				want = int(n.ToInteger())
			}
			var found *wftest.NodeRunResult
			rs := s.result().NodeRuns
			for i := range rs {
				if rs[i].Node == node && (want == 0 || rs[i].Number == want) {
					found = &rs[i]
				}
			}
			if found == nil {
				return goja.Undefined()
			}
			return b.toJS(found.Output)
		},
		"calls": func(c goja.FunctionCall) goja.Value {
			out := []any{}
			for _, call := range s.result().Calls[c.Argument(0).String()] {
				out = append(out, callMap(call))
			}
			return b.toJS(out)
		},
	}
	for k, f := range methods {
		if err := o.Set(k, f); err != nil {
			b.throw(err)
		}
	}
	return o
}

func (s *sessionState) count(node string) int {
	n := 0
	for _, nr := range s.result().NodeRuns {
		if nr.Node == node {
			n++
		}
	}
	return n
}
