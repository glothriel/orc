package nodes_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"orc/internal/core"
	"orc/internal/core/mocks"
	"orc/internal/nodes"
	storemem "orc/internal/store/memory"
)

// vc is a ValidationContext mock that knows a few files, workflows and nodes.
func vc(t *testing.T) *mocks.MockValidationContext {
	ctrl := gomock.NewController(t)
	m := mocks.NewMockValidationContext(ctrl)
	files := map[string]string{"prompts/dev.md": "dev", "prompts/x.md": "x",
		"schemas/plan.json":     `{"type":"object","properties":{"title":{"type":"string"}}}`,
		"schemas/reserved.json": `{"type":"object","properties":{"verdict":{"type":"string"},"session_id":{"type":"string"}}}`,
		"schemas/broken.json":   `{`}
	m.EXPECT().File(gomock.Any()).DoAndReturn(func(p string) (string, bool) { src, ok := files[p]; return src, ok }).AnyTimes()
	m.EXPECT().WorkflowExists(gomock.Any()).DoAndReturn(func(n string) bool { return n == "task" || n == "imaged" }).AnyTimes()
	m.EXPECT().WorkflowNamesImage(gomock.Any()).DoAndReturn(func(n string) bool { return n == "imaged" }).AnyTimes()
	m.EXPECT().Node(gomock.Any()).DoAndReturn(func(id string) (core.NodeSpec, bool) {
		switch id {
		case "impl":
			return core.NodeSpec{ID: "impl", Type: "agent"}, true
		case "chk":
			return core.NodeSpec{ID: "chk", Type: "check"}, true
		}
		return core.NodeSpec{}, false
	}).AnyTimes()
	m.EXPECT().Script(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
	return m
}

func spec(typ string, attrs map[string]any) core.NodeSpec {
	return core.NodeSpec{ID: "n", Type: typ, Line: 3, Lines: map[string]int{}, Attrs: attrs}
}

func messages(probs []core.Problem) []string {
	var out []string
	for _, p := range probs {
		out = append(out, p.Message)
	}
	return out
}

func TestValidate(t *testing.T) {
	maps := storemem.NewMaps()
	defs := storemem.NewWorkflows()
	tests := []struct {
		name string
		typ  core.NodeType
		spec core.NodeSpec
		want []string
	}{
		{"end ok", nodes.NewEnd(), spec("end", map[string]any{"status": "failed"}), nil},
		{"end bad status", nodes.NewEnd(), spec("end", map[string]any{"status": 1.0}), []string{`node "n": attribute "status" must be a string`}},
		{"script missing code", nodes.NewScript(), spec("script", map[string]any{}), []string{`node "n": missing required attribute "code"`}},
		{"wait ok", nodes.NewWait(), spec("wait", map[string]any{"timeout": "30m", "event": []any{
			map[string]any{"type": "a", "match": map[string]any{"pr": "x"}}, map[string]any{"type": "b"}}}), nil},
		{"wait empty list", nodes.NewWait(), spec("wait", map[string]any{"event": []any{}}), []string{
			`node "n": wait needs a non-empty event list or a timeout: event: [{type: <event type>, match: {...}}, ...]`}},
		{"wait single string", nodes.NewWait(), spec("wait", map[string]any{"event": "a"}), []string{
			`node "n": event must be a list: event: [{type: <event type>, match: {...}}, ...]`}},
		{"wait timer only", nodes.NewWait(), spec("wait", map[string]any{"timeout": "1h"}), nil},
		{"wait timer empty list", nodes.NewWait(), spec("wait", map[string]any{"timeout": "{{nodes.w.d}}", "event": []any{}}), nil},
		{"wait neither", nodes.NewWait(), spec("wait", map[string]any{}), []string{
			`node "n": wait needs a non-empty event list or a timeout: event: [{type: <event type>, match: {...}}, ...]`}},
		{"wait templated timeout", nodes.NewWait(), spec("wait", map[string]any{"timeout": "{{x}}s"}), nil},
		{"wait top-level match", nodes.NewWait(), spec("wait", map[string]any{"event": []any{map[string]any{"type": "a"}}, "match": map[string]any{}}), []string{
			`node "n": wait has no match: give each event its own, event: [{type: <event type>, match: {...}}, ...]`}},
		{"wait bad entries", nodes.NewWait(), spec("wait", map[string]any{"event": []any{
			"a",
			map[string]any{"type": "timeout"},
			map[string]any{"type": "b", "x": 1.0},
			map[string]any{"type": "b"},
			map[string]any{"match": map[string]any{}},
			map[string]any{"type": "c", "match": "x"},
		}}), []string{
			`node "n": event[0] must be a mapping {type, match}: event: [{type: <event type>, match: {...}}, ...]`,
			`node "n": event[1]: type must not be "timeout"`,
			`node "n": event[2]: unknown key "x" (type, match)`,
			`node "n": event[3]: type b appears twice`,
			`node "n": event[4]: type is required`,
			`node "n": event[5]: match must be a mapping`,
		}},
		{"wait bad duration", nodes.NewWait(), spec("wait", map[string]any{"event": []any{map[string]any{"type": "a"}}, "timeout": "xd"}), []string{`node "n": attribute "timeout" must be a duration (e.g. 30m, 14d)`}},
		{"map ok", nodes.NewMap(maps, defs), spec("map", map[string]any{"items": "{{x}}", "key": "{{item}}", "run": "task", "concurrency": map[string]any{"total": 2.0, "per_group": 1.0}}), nil},
		{"map bad", nodes.NewMap(maps, defs), spec("map", map[string]any{"items": "{{x}}", "key": "{{item}}", "run": "nope", "concurrency": map[string]any{"total": 0.5, "max": 1.0}}), []string{
			`node "n": run: workflow "nope" does not exist`,
			`node "n": unknown concurrency key "max"`,
			`node "n": concurrency.total must be a positive integer`,
		}},
		{"map sandbox parent", nodes.NewMap(maps, defs), spec("map", map[string]any{"items": "{{x}}", "key": "{{item}}", "run": "task", "sandbox": "parent"}), nil},
		{"map parent with image", nodes.NewMap(maps, defs), spec("map", map[string]any{"items": "{{x}}", "key": "{{item}}", "run": "imaged", "sandbox": "parent"}), []string{`node "n": run: workflow "imaged" sets sandbox.image, which a child with sandbox: parent cannot switch`}},
		{"map sandbox bad", nodes.NewMap(maps, defs), spec("map", map[string]any{"items": "{{x}}", "key": "{{item}}", "run": "task", "sandbox": "other"}), []string{`node "n": sandbox must be "own" or "parent" (not templated), got "other"`}},
		{"map sandbox templated", nodes.NewMap(maps, defs), spec("map", map[string]any{"items": "{{x}}", "key": "{{item}}", "run": "task", "sandbox": "{{vars.s}}"}), []string{`node "n": sandbox must be "own" or "parent" (not templated), got "{{vars.s}}"`}},
		{"agent ok", nodes.NewAgent(nil), spec("agent", map[string]any{"role": "dev", "verdicts": []any{"approve", "changes"}, "session": "continue(impl)",
			"prompt": map[string]any{"file": "prompts/x.md", "with": map[string]any{}}, "result": map[string]any{"$ref": "schemas/plan.json"}}), nil},
		{"agent limit verdict", nodes.NewAgent(nil), spec("agent", map[string]any{"prompt": "x", "verdicts": []any{"limit"}}), []string{`node "n": verdict "limit" is a reserved port name`}},
		{"agent needs role or prompt", nodes.NewAgent(nil), spec("agent", map[string]any{}), []string{`node "n": agent needs role or prompt`}},
		{"agent bad", nodes.NewAgent(nil), spec("agent", map[string]any{"role": "ghost", "verdicts": []any{"failed"}, "session": "resume(impl)",
			"result": map[string]any{"$ref": "schemas/none.json"}}), []string{
			`node "n": role file prompts/ghost.md does not exist`,
			`node "n": verdicts must be unique, non-empty and not "failed"`,
			`node "n": result $ref schemas/none.json does not exist`,
			`node "n": session must be continue(<agent node>), got "resume(impl)"`,
		}},
		{"agent result reserved ref", nodes.NewAgent(nil), spec("agent", map[string]any{"prompt": "x", "result": map[string]any{"$ref": "schemas/reserved.json"}}),
			[]string{`node "n": result schema declares fields set by orc: verdict, session_id`}},
		{"agent result reserved inline", nodes.NewAgent(nil), spec("agent", map[string]any{"prompt": "x",
			"result": map[string]any{"type": "object", "properties": map[string]any{"edge": map[string]any{}}}}),
			[]string{`node "n": result schema declares fields set by orc: edge`}},
		{"agent result broken ref", nodes.NewAgent(nil), spec("agent", map[string]any{"prompt": "x", "result": map[string]any{"$ref": "schemas/broken.json"}}),
			[]string{`node "n": result $ref schemas/broken.json: unexpected end of JSON input`}},
		{"agent continue missing", nodes.NewAgent(nil), spec("agent", map[string]any{"prompt": "x", "session": "continue(ghost)"}), []string{`node "n": continue(ghost): node does not exist`}},
		{"agent continue non agent", nodes.NewAgent(nil), spec("agent", map[string]any{"prompt": "x", "session": "continue(chk)"}), []string{`node "n": continue(chk): node is check, not agent`}},
		{"agent continue self", nodes.NewAgent(nil), spec("agent", map[string]any{"prompt": "x", "session": "continue(n)"}), []string{`node "n": continue(n) must point to another agent node`}},
		{"agent prompt map bad", nodes.NewAgent(nil), spec("agent", map[string]any{"prompt": map[string]any{"file": "prompts/none.md", "with": 1.0, "extra": 1.0}}), []string{
			`node "n": unknown prompt key "extra"`,
			`node "n": prompt file prompts/none.md does not exist`,
			`node "n": prompt.with must be a mapping`,
		}},
		{"agent prompt map without file", nodes.NewAgent(nil), spec("agent", map[string]any{"prompt": map[string]any{}}), []string{`node "n": prompt.file must be a string`}},
		{"agent prompt wrong type", nodes.NewAgent(nil), spec("agent", map[string]any{"prompt": 1.0}), []string{`node "n": prompt must be a string or {file, with}`}},
		{"check run", nodes.NewCheck(), spec("check", map[string]any{"run": "validate", "timeout": "1h"}), nil},
		{"check neither", nodes.NewCheck(), spec("check", map[string]any{}), []string{`node "n": exactly one of run and cmd is required`}},
		{"check bad run", nodes.NewCheck(), spec("check", map[string]any{"run": "lint"}), []string{`node "n": run must be validate or setup, got "lint"`}},
		{"check env ok", nodes.NewCheck(), spec("check", map[string]any{"cmd": "x", "env": map[string]any{"BASE_REF": "{{input.base}}"}}), nil},
		{"check env not a mapping", nodes.NewCheck(), spec("check", map[string]any{"cmd": "x", "env": "A=1"}), []string{`node "n": attribute "env" must be a mapping`}},
		{"check env non-string", nodes.NewCheck(), spec("check", map[string]any{"cmd": "x", "env": map[string]any{"N": 1.0}}), []string{`node "n": env value of "N" must be a string`}},
		{"check env reserved", nodes.NewCheck(), spec("check", map[string]any{"cmd": "x", "env": map[string]any{"ORC_WORKSPACE": "/x"}}), []string{`node "n": env name "ORC_WORKSPACE" is reserved: names starting with ORC_ are not allowed`}},
		{"declared unknown attr", nodes.NewGitPush(), spec("git.push", map[string]any{"msg": "x"}), []string{`node "n": unknown attribute "msg" for type git.push`}},
		{"declared required", nodes.NewJiraComment(nil), spec("jira.comment", map[string]any{}), []string{`node "n": missing required attribute "body"`}},
		{"declared list attr", nodes.NewGitHubPR(nil, nil, nil, nil), spec("github.pr", map[string]any{"labels": []any{"a"}}), nil},
		{"rebase ok", nodes.NewGitRebase(), spec("git.rebase", map[string]any{"onto": "feature/x", "message": "m"}), nil},
		{"rebase missing", nodes.NewGitRebase(), spec("git.rebase", map[string]any{"onto": 1}), []string{`node "n": missing required attribute "message"`, `node "n": attribute "onto" must be a string`}},
		{"push force", nodes.NewGitPush(), spec("git.push", map[string]any{"force": true}), nil},
		{"push force type", nodes.NewGitPush(), spec("git.push", map[string]any{"force": "yes"}), []string{`node "n": attribute "force" must be true or false`}},
		{"agent capabilities ok", nodes.NewAgent(nil), spec("agent", map[string]any{"prompt": "p", "capabilities": map[string]any{"x.y": map[string]any{"a": "{{input.a}}"}}}), nil},
		{"agent capabilities not a mapping", nodes.NewAgent(nil), spec("agent", map[string]any{"prompt": "p", "capabilities": []any{"x"}}), []string{`node "n": attribute "capabilities" must be a mapping`}},
		{"agent capability not a mapping", nodes.NewAgent(nil), spec("agent", map[string]any{"prompt": "p", "capabilities": map[string]any{"x": "y"}}), []string{`node "n": capability "x" must be a mapping of parameters`}},
		{"agent model", nodes.NewAgent(nil), spec("agent", map[string]any{"prompt": "p", "model": 1}), []string{`node "n": attribute "model" must be a string`}},
		{"agent commit", nodes.NewAgent(nil), spec("agent", map[string]any{"prompt": "p", "commit": 1}), []string{`node "n": attribute "commit" must be a string`}},
		{"sync-base no from", nodes.NewGitSyncBase(), spec("git.sync-base", map[string]any{"from": "x"}), []string{`node "n": unknown attribute "from" for type git.sync-base`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, messages(tt.typ.Validate(tt.spec, vc(t))))
		})
	}
}

func TestWorkspaceOnlyOnEdgeTypes(t *testing.T) {
	ws := map[string]any{"repo": "org/api"}
	for _, typ := range []core.NodeType{nodes.NewEnd(), nodes.NewWait(), nodes.NewJiraComment(nil), nodes.NewReposCatalog(nil, nil, nil, nil, nil), nodes.NewGitHubComment(nil), nodes.NewGitHubMerge(nil, nil, nil, nil)} {
		s := spec("x", map[string]any{"event": []any{map[string]any{"type": "e"}}, "body": "b", "target": "t", "pr": "1"})
		s.Workspace = ws
		require.Contains(t, messages(typ.Validate(s, vc(t))), `node "n": type x does not accept workspace`)
	}
	for _, typ := range []core.NodeType{nodes.NewGitPush(), nodes.NewGitSyncBase(), nodes.NewGitHubPR(nil, nil, nil, nil)} {
		s := spec("x", nil)
		s.Workspace = ws
		require.Empty(t, typ.Validate(s, vc(t)))
	}
	s := spec("script", map[string]any{"code": "return {port: 'a'}"})
	s.Workspace = ws
	require.Len(t, nodes.NewScript().Validate(s, vc(t)), 1)
	s = spec("map", map[string]any{"items": "x", "key": "k", "run": "task"})
	s.Workspace = ws
	require.Len(t, nodes.NewMap(nil, nil).Validate(s, vc(t)), 1)
}

func TestPorts(t *testing.T) {
	tests := []struct {
		name string
		typ  core.NodeType
		spec core.NodeSpec
		want []string
	}{
		{"end", nodes.NewEnd(), spec("end", nil), nil},
		{"script", nodes.NewScript(), core.NodeSpec{On: map[string]string{"b": "x", "a": "y", "failed": "z"}}, []string{"failed", "a", "b"}},
		{"wait one", nodes.NewWait(), spec("wait", map[string]any{"event": []any{map[string]any{"type": "e"}}}), []string{"e"}},
		{"wait list timeout", nodes.NewWait(), spec("wait", map[string]any{"event": []any{map[string]any{"type": "a"}, map[string]any{"type": "b"}}, "timeout": "1h"}), []string{"a", "b", "timeout"}},
		{"map", nodes.NewMap(nil, nil), spec("map", nil), []string{"done", "failed", "invalid"}},
		{"agent verdicts", nodes.NewAgent(nil), spec("agent", map[string]any{"verdicts": []any{"approve", "changes"}}), []string{"approve", "changes", "failed"}},
		{"agent done", nodes.NewAgent(nil), spec("agent", nil), []string{"done", "failed"}},
		{"check", nodes.NewCheck(), spec("check", nil), []string{"pass", "fail", "failed"}},
		{"git.sync-base", nodes.NewGitSyncBase(), spec("x", nil), []string{"up-to-date", "merged", "conflict", "failed"}},
		{"git.push", nodes.NewGitPush(), spec("x", nil), []string{"done", "failed"}},
		{"git.rebase", nodes.NewGitRebase(), spec("x", nil), []string{"up-to-date", "rebased", "conflict", "failed"}},
		{"github.pr", nodes.NewGitHubPR(nil, nil, nil, nil), spec("x", nil), []string{"done", "failed"}},
		{"github.comment", nodes.NewGitHubComment(nil), spec("x", nil), []string{"done", "failed"}},
		{"github.merge", nodes.NewGitHubMerge(nil, nil, nil, nil), spec("x", nil), []string{"done", "failed"}},
		{"jira.comment", nodes.NewJiraComment(nil), spec("x", nil), []string{"done", "failed"}},
		{"repos.catalog", nodes.NewReposCatalog(nil, nil, nil, nil, nil), spec("x", nil), []string{"done", "failed"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, tt.typ.Ports(tt.spec))
		})
	}
}

// passThrough makes a Durable mock run steps live with JSON round trips.
func passThrough(d *mocks.MockDurable) {
	d.EXPECT().Step(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(ctx context.Context, _ string, fn core.StepFunc, out any) error {
			v, err := fn(ctx)
			if err != nil {
				return err
			}
			if out == nil {
				return nil
			}
			b, _ := json.Marshal(v)
			return json.Unmarshal(b, out)
		}).AnyTimes()
}

func TestWaitExecute(t *testing.T) {
	ctrl := gomock.NewController(t)
	d := mocks.NewMockDurable(ctrl)
	passThrough(d)
	ev := mocks.NewMockEvaluator(ctrl)
	events := []any{
		map[string]any{"type": "github.pr_merged", "match": map[string]any{"pr": "{{input.pr}}"}},
		map[string]any{"type": "github.pr_closed"},
	}
	ev.EXPECT().Render(gomock.Any(), gomock.Any(), events).Return([]any{
		map[string]any{"type": "github.pr_merged", "match": map[string]any{"pr": "org/a#1"}},
		map[string]any{"type": "github.pr_closed"},
	}, nil)
	ev.EXPECT().Render(gomock.Any(), gomock.Any(), "2d").Return("2d", nil)
	waiter := mocks.NewMockEventWaiter(ctrl)
	started := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	since := started.Add(-time.Minute)
	waiter.EXPECT().Wait(gomock.Any(), d, core.WaitRequest{
		SubscriptionID: "i/w/2", WorkflowRunID: "i", Node: "w", Number: 2, Prefix: "w#2",
		Events: []core.EventFilter{{Type: "github.pr_merged", Match: map[string]any{"pr": "org/a#1"}}, {Type: "github.pr_closed"}},
		Since:  since, Exclude: []string{"k1"}, Timeout: 48 * time.Hour,
	}).Return(core.WaitResult{Event: core.Event{Type: "github.pr_closed", Data: map[string]any{"pr": "org/a#1"}}}, nil)
	x := core.ExecContext{WorkflowRun: core.RunInput{WorkflowRunID: "i"}, Node: "w", Number: 2, Prefix: "w#2", StartedAt: started,
		EventsSince: since, Consumed: []string{"k1"}, Durable: d, Eval: ev, Events: waiter}
	out, err := nodes.NewWait().Execute(context.Background(), x, spec("wait", map[string]any{"event": events, "timeout": "2d"}))
	require.NoError(t, err)
	require.Equal(t, "github.pr_closed", out.Port)
	require.Equal(t, "github.pr_closed", out.Event.Type)
	require.Equal(t, map[string]any{"pr": "org/a#1"}, out.Output["data"])
	require.True(t, out.Waited, "it subscribed: the node's next window starts at its end")

	ev.EXPECT().Render(gomock.Any(), gomock.Any(), events).Return([]any{map[string]any{"type": "github.pr_closed"}}, nil)
	waiter.EXPECT().Wait(gomock.Any(), d, gomock.Any()).Return(core.WaitResult{Event: core.Event{Type: "github.pr_closed"}, FromPending: true}, nil)
	out, err = nodes.NewWait().Execute(context.Background(), x, spec("wait", map[string]any{"event": events}))
	require.NoError(t, err)
	require.Equal(t, "github.pr_closed", out.Port)
	require.False(t, out.Waited, "a pending event: the wait looked at no new event, the window stays")

	ev.EXPECT().Render(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil, errors.New("bad template"))
	_, err = nodes.NewWait().Execute(context.Background(), x, spec("wait", map[string]any{"event": []any{map[string]any{"type": "e", "match": map[string]any{"x": "{{"}}}}))
	require.ErrorContains(t, err, "bad template")
}

func TestWaitTimerExecute(t *testing.T) {
	ctrl := gomock.NewController(t)
	d := mocks.NewMockDurable(ctrl)
	passThrough(d)
	ev := mocks.NewMockEvaluator(ctrl)
	waiter := mocks.NewMockEventWaiter(ctrl)
	x := core.ExecContext{WorkflowRun: core.RunInput{WorkflowRunID: "i"}, Node: "w", Number: 1, Prefix: "w#1", Durable: d, Eval: ev, Events: waiter}
	timer := spec("wait", map[string]any{"timeout": "{{t}}"})

	ev.EXPECT().Render(gomock.Any(), gomock.Any(), "{{t}}").Return("90m", nil)
	waiter.EXPECT().Wait(gomock.Any(), d, gomock.Any()).DoAndReturn(func(_ context.Context, _ core.Durable, req core.WaitRequest) (core.WaitResult, error) {
		require.Empty(t, req.Events)
		require.Equal(t, 90*time.Minute, req.Timeout)
		return core.WaitResult{TimedOut: true}, nil
	})
	out, err := nodes.NewWait().Execute(context.Background(), x, timer)
	require.NoError(t, err)
	require.Equal(t, nodes.PortTimeout, out.Port)

	ev.EXPECT().Render(gomock.Any(), gomock.Any(), "{{t}}").Return("-5s", nil)
	out, err = nodes.NewWait().Execute(context.Background(), x, timer)
	require.NoError(t, err)
	require.Equal(t, nodes.PortTimeout, out.Port, "a past timeout leaves at once, without waiting")

	ev.EXPECT().Render(gomock.Any(), gomock.Any(), "{{t}}").Return("", nil)
	_, err = nodes.NewWait().Execute(context.Background(), x, timer)
	require.ErrorContains(t, err, "timeout is empty")

	ev.EXPECT().Render(gomock.Any(), gomock.Any(), "{{t}}").Return("soon", nil)
	_, err = nodes.NewWait().Execute(context.Background(), x, timer)
	require.ErrorContains(t, err, `invalid duration "soon"`)

	waiter.EXPECT().Wait(gomock.Any(), d, gomock.Any()).Return(core.WaitResult{Interrupted: true}, nil)
	ev.EXPECT().Render(gomock.Any(), gomock.Any(), "{{t}}").Return("1h", nil)
	out, err = nodes.NewWait().Execute(context.Background(), x, timer)
	require.NoError(t, err)
	require.Equal(t, core.PortInterrupted, out.Port)
}

func TestScriptExecute(t *testing.T) {
	ctrl := gomock.NewController(t)
	d := mocks.NewMockDurable(ctrl)
	passThrough(d)
	ev := mocks.NewMockEvaluator(ctrl)
	x := core.ExecContext{Prefix: "s#1", Durable: d, Eval: ev}
	s := spec("script", map[string]any{"code": "return x"})
	s.On = map[string]string{"ok": "next"}
	tests := []struct {
		name    string
		result  any
		err     error
		want    core.Outcome
		wantErr string
	}{
		{"ok", map[string]any{"port": "ok", "vars": map[string]any{"a": 1.0}, "output": "o"}, nil,
			core.Outcome{Port: "ok", Vars: map[string]any{"a": 1.0}, Output: map[string]any{"output": "o"}}, ""},
		{"null vars", map[string]any{"port": "ok", "vars": nil}, nil, core.Outcome{Port: "ok", Output: map[string]any{"output": nil}}, ""},
		{"eval error", nil, errors.New("boom"), core.Outcome{}, "boom"},
		{"not an object", "x", nil, core.Outcome{}, "must return an object"},
		{"no port", map[string]any{}, nil, core.Outcome{}, "no string port"},
		{"unknown port", map[string]any{"port": "zz"}, nil, core.Outcome{}, `port "zz"`},
		{"bad vars", map[string]any{"port": "ok", "vars": []any{}}, nil, core.Outcome{}, "vars must be an object"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ev.EXPECT().Script(gomock.Any(), gomock.Any(), "return x").Return(tt.result, tt.err)
			out, err := nodes.NewScript().Execute(context.Background(), x, s)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, out)
		})
	}
}

func TestEndExecute(t *testing.T) {
	out, err := nodes.NewEnd().Execute(context.Background(), core.ExecContext{}, spec("end", nil))
	require.NoError(t, err)
	require.Equal(t, core.WorkflowRunSuccess, out.Final.Status)
	out, err = nodes.NewEnd().Execute(context.Background(), core.ExecContext{}, spec("end", map[string]any{"status": "failed"}))
	require.NoError(t, err)
	require.Equal(t, core.WorkflowRunFailed, out.Final.Status)
}

func TestMapExpandStoreErrors(t *testing.T) {
	ctrl := gomock.NewController(t)
	d := mocks.NewMockDurable(ctrl)
	passThrough(d)
	ev := mocks.NewMockEvaluator(ctrl)
	ev.EXPECT().Render(gomock.Any(), gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, env core.EvalEnv, v any) (any, error) {
		if v == "{{items}}" {
			return []any{"a"}, nil
		}
		return env.Scope["item"], nil
	}).AnyTimes()
	maps := mocks.NewMockMapStore(ctrl)
	defs := mocks.NewMockWorkflowStore(ctrl)
	defs.EXPECT().Latest(gomock.Any(), "task").Return(core.Workflow{Hash: "h"}, nil).AnyTimes()
	s := spec("map", map[string]any{"items": "{{items}}", "key": "{{item}}", "run": "task"})
	s.ID = "m"
	x := core.ExecContext{WorkflowRun: core.RunInput{WorkflowRunID: "i"}, Prefix: "m#1", Durable: d, Eval: ev, Env: core.EvalEnv{Scope: map[string]any{}},
		Interrupted: func(context.Context) (bool, error) { return false, nil }}

	maps.EXPECT().Get(gomock.Any(), "i", "m").Return(core.MapExpansion{}, errors.New("db down"))
	_, err := nodes.NewMap(maps, defs).Execute(context.Background(), x, s)
	require.ErrorContains(t, err, "db down")

	maps.EXPECT().Get(gomock.Any(), "i", "m").Return(core.MapExpansion{}, core.ErrNotFound)
	maps.EXPECT().Upsert(gomock.Any(), gomock.Any()).Return(errors.New("disk full"))
	_, err = nodes.NewMap(maps, defs).Execute(context.Background(), x, s)
	require.ErrorContains(t, err, "disk full")

	maps.EXPECT().Get(gomock.Any(), "i", "m").Return(core.MapExpansion{}, core.ErrNotFound)
	maps.EXPECT().Upsert(gomock.Any(), gomock.Any()).Return(nil)
	d2 := mocks.NewMockDurable(ctrl)
	passThrough(d2)
	d2.EXPECT().StartChild(gomock.Any(), core.RunInput{WorkflowRunID: "i/m/a", WorkflowHash: "h", Input: map[string]any{}, ParentID: "i", ParentNode: "m", Key: "a"}).
		Return(errors.New("host down"))
	x.Durable = d2
	_, err = nodes.NewMap(maps, defs).Execute(context.Background(), x, s)
	require.ErrorContains(t, err, "host down")
}

func TestMapSandboxOwner(t *testing.T) {
	for _, tc := range []struct {
		name, sandbox string
		run           core.RunInput
		want          string
	}{
		{"parent of a root", "parent", core.RunInput{WorkflowRunID: "i"}, "i"},
		{"parent is transitive", "parent", core.RunInput{WorkflowRunID: "i/m/a", SandboxRunID: "i"}, "i"},
		{"own", "own", core.RunInput{WorkflowRunID: "i", SandboxRunID: "x"}, ""},
		{"no key", "", core.RunInput{WorkflowRunID: "i", SandboxRunID: "x"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			d := mocks.NewMockDurable(ctrl)
			passThrough(d)
			ev := mocks.NewMockEvaluator(ctrl)
			ev.EXPECT().Render(gomock.Any(), gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, env core.EvalEnv, v any) (any, error) {
				if v == "{{items}}" {
					return []any{"a"}, nil
				}
				return env.Scope["item"], nil
			}).AnyTimes()
			maps := mocks.NewMockMapStore(ctrl)
			maps.EXPECT().Get(gomock.Any(), gomock.Any(), "m").Return(core.MapExpansion{}, core.ErrNotFound)
			maps.EXPECT().Upsert(gomock.Any(), gomock.Any()).Return(nil)
			defs := mocks.NewMockWorkflowStore(ctrl)
			defs.EXPECT().Latest(gomock.Any(), "task").Return(core.Workflow{Hash: "h"}, nil)
			attrs := map[string]any{"items": "{{items}}", "key": "{{item}}", "run": "task"}
			if tc.sandbox != "" {
				attrs["sandbox"] = tc.sandbox
			}
			s := spec("map", attrs)
			s.ID = "m"
			x := core.ExecContext{WorkflowRun: tc.run, Prefix: "m#1", Durable: d, Eval: ev, Env: core.EvalEnv{Scope: map[string]any{}},
				Interrupted: func(context.Context) (bool, error) { return false, nil }}
			d.EXPECT().StartChild(gomock.Any(), core.RunInput{WorkflowRunID: tc.run.WorkflowRunID + "/m/a", WorkflowHash: "h", Input: map[string]any{},
				ParentID: tc.run.WorkflowRunID, ParentNode: "m", Key: "a", SandboxRunID: tc.want}).Return(errors.New("stop"))
			_, err := nodes.NewMap(maps, defs).Execute(context.Background(), x, s)
			require.ErrorContains(t, err, "stop")
		})
	}
}

func TestAgentLimitPorts(t *testing.T) {
	limited := spec("agent", map[string]any{"prompt": "x"})
	limited.On = map[string]string{"limit": "rest"}
	require.Equal(t, []string{"done", "failed", "limit"}, nodes.NewAgent(nil).Ports(limited))
}

func TestMapChildImage(t *testing.T) {
	for _, tc := range []struct {
		name    string
		sandbox string
		wf      map[string]any
		run     core.RunInput
		want    string
	}{
		{"own takes the workflow image", "own", map[string]any{"image": "big"}, core.RunInput{WorkflowRunID: "i", Image: "old"}, "big"},
		{"own passes the inherited one", "own", nil, core.RunInput{WorkflowRunID: "i", Image: "old"}, "old"},
		{"own with none", "own", nil, core.RunInput{WorkflowRunID: "i"}, ""},
		{"parent takes none", "parent", map[string]any{"image": "big"}, core.RunInput{WorkflowRunID: "i", Image: "old"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			d := mocks.NewMockDurable(ctrl)
			passThrough(d)
			ev := mocks.NewMockEvaluator(ctrl)
			ev.EXPECT().Render(gomock.Any(), gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, _ core.EvalEnv, v any) (any, error) {
				if v == "{{items}}" {
					return []any{"a"}, nil
				}
				return v, nil
			}).AnyTimes()
			maps := mocks.NewMockMapStore(ctrl)
			maps.EXPECT().Get(gomock.Any(), gomock.Any(), "m").Return(core.MapExpansion{}, core.ErrNotFound)
			maps.EXPECT().Upsert(gomock.Any(), gomock.Any()).Return(nil)
			defs := mocks.NewMockWorkflowStore(ctrl)
			defs.EXPECT().Latest(gomock.Any(), "task").Return(core.Workflow{Hash: "h"}, nil)
			s := spec("map", map[string]any{"items": "{{items}}", "key": "{{item}}", "run": "task", "sandbox": tc.sandbox})
			s.ID = "m"
			x := core.ExecContext{WorkflowRun: tc.run, Workflow: core.Workflow{Sandbox: tc.wf}, Prefix: "m#1", Durable: d, Eval: ev, Env: core.EvalEnv{Scope: map[string]any{}},
				Interrupted: func(context.Context) (bool, error) { return false, nil }}
			want := core.RunInput{WorkflowRunID: "i/m/a", WorkflowHash: "h", ParentID: "i", ParentNode: "m", Key: "a", Image: tc.want}
			if tc.sandbox == "parent" {
				want.SandboxRunID = "i"
			}
			d.EXPECT().StartChild(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, in core.RunInput) error {
				require.Equal(t, want.Image, in.Image)
				require.Equal(t, want.SandboxRunID, in.SandboxRunID)
				return errors.New("stop")
			})
			_, err := nodes.NewMap(maps, defs).Execute(context.Background(), x, s)
			require.ErrorContains(t, err, "stop")
		})
	}
}
