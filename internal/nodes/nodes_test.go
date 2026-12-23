package nodes_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"orc/internal/core"
	"orc/internal/core/mocks"
	"orc/internal/integrations/discord"
	"orc/internal/integrations/feed"
	"orc/internal/integrations/github"
	"orc/internal/integrations/jira"
	"orc/internal/integrations/slack"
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
			return core.NodeSpec{ID: "chk", Type: "shell"}, true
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
			`node "n": event[2]: unknown key "x" (type, match, priority, set)`,
			`node "n": event[3]: type b appears twice`,
			`node "n": event[4]: type is required`,
			`node "n": event[5]: match must be a mapping`,
		}},
		{"wait batch full", nodes.NewWait(), spec("wait", map[string]any{"event": []any{map[string]any{"type": "a"}}, "batch": map[string]any{"max": 5.0, "quiet": "30s", "max_delay": "5m"}}), nil},
		{"wait batch max only", nodes.NewWait(), spec("wait", map[string]any{"event": []any{map[string]any{"type": "a"}}, "batch": map[string]any{"max": 1.0}}), nil},
		{"wait batch bad max", nodes.NewWait(), spec("wait", map[string]any{"event": []any{map[string]any{"type": "a"}}, "batch": map[string]any{"max": 0.0}}), []string{`node "n": batch.max must be a positive integer`}},
		{"wait batch fractional max", nodes.NewWait(), spec("wait", map[string]any{"event": []any{map[string]any{"type": "a"}}, "batch": map[string]any{"max": 1.5}}), []string{`node "n": batch.max must be a positive integer`}},
		{"wait batch no max", nodes.NewWait(), spec("wait", map[string]any{"event": []any{map[string]any{"type": "a"}}, "batch": map[string]any{"quiet": "1s", "max_delay": "2s"}}), []string{`node "n": batch.max is required`}},
		{"wait batch bad duration", nodes.NewWait(), spec("wait", map[string]any{"event": []any{map[string]any{"type": "a"}}, "batch": map[string]any{"max": 2.0, "quiet": "x", "max_delay": "2s"}}), []string{`node "n": batch.quiet must be a positive static duration (e.g. 30s, 5m)`}},
		{"wait batch templated duration", nodes.NewWait(), spec("wait", map[string]any{"event": []any{map[string]any{"type": "a"}}, "batch": map[string]any{"max": 2.0, "quiet": "{{x}}s", "max_delay": "2s"}}), []string{`node "n": batch.quiet must be a positive static duration (e.g. 30s, 5m)`}},
		{"wait batch quiet alone", nodes.NewWait(), spec("wait", map[string]any{"event": []any{map[string]any{"type": "a"}}, "batch": map[string]any{"max": 2.0, "quiet": "1s"}}), []string{`node "n": batch.quiet and batch.max_delay are given together`}},
		{"wait batch max_delay alone", nodes.NewWait(), spec("wait", map[string]any{"event": []any{map[string]any{"type": "a"}}, "batch": map[string]any{"max": 2.0, "max_delay": "1s"}}), []string{`node "n": batch.quiet and batch.max_delay are given together`}},
		{"wait batch delay below quiet", nodes.NewWait(), spec("wait", map[string]any{"event": []any{map[string]any{"type": "a"}}, "batch": map[string]any{"max": 2.0, "quiet": "2s", "max_delay": "1s"}}), []string{`node "n": batch.max_delay must not be less than batch.quiet`}},
		{"wait batch unknown key", nodes.NewWait(), spec("wait", map[string]any{"event": []any{map[string]any{"type": "a"}}, "batch": map[string]any{"max": 2.0, "x": 1.0}}), []string{`node "n": batch: unknown key "x" (max, quiet, max_delay)`}},
		{"wait batch not mapping", nodes.NewWait(), spec("wait", map[string]any{"event": []any{map[string]any{"type": "a"}}, "batch": "x"}), []string{`node "n": batch must be a mapping: batch: {max: <n>, quiet: <duration>, max_delay: <duration>}`}},
		{"wait batch without event", nodes.NewWait(), spec("wait", map[string]any{"timeout": "1h", "event": []any{}, "batch": map[string]any{"max": 2.0}}), []string{`node "n": batch needs a non-empty event list`}},
		{"wait priority ok", nodes.NewWait(), spec("wait", map[string]any{"event": []any{map[string]any{"type": "a", "priority": 2.0}, map[string]any{"type": "b", "priority": "{{event.data.n}}"}}}), nil},
		{"wait set ok", nodes.NewWait(), spec("wait", map[string]any{"event": []any{map[string]any{"type": "a", "set": map[string]any{"x": "{{event.type}}"}}}}), nil},
		{"wait set bad", nodes.NewWait(), spec("wait", map[string]any{"event": []any{map[string]any{"type": "a", "set": "x"}}}), []string{
			`node "n": event[0]: set must be a mapping`}},
		{"wait set with batch", nodes.NewWait(), spec("wait", map[string]any{"batch": map[string]any{"max": 2.0}, "event": []any{map[string]any{"type": "a", "set": map[string]any{"x": "1"}}}}), []string{
			`node "n": event[0]: set is not allowed with batch`}},
		{"wait priority bad", nodes.NewWait(), spec("wait", map[string]any{"event": []any{
			map[string]any{"type": "a", "priority": 1.5}, map[string]any{"type": "b", "priority": "high"},
			map[string]any{"type": "c", "priority": true}, map[string]any{"type": "d", "priority": []any{1.0}}}}), []string{
			`node "n": event[0]: priority must be an integer or a template (a string with {{)`,
			`node "n": event[1]: priority must be an integer or a template (a string with {{)`,
			`node "n": event[2]: priority must be an integer or a template (a string with {{)`,
			`node "n": event[3]: priority must be an integer or a template (a string with {{)`}},
		{"wait bad duration", nodes.NewWait(), spec("wait", map[string]any{"event": []any{map[string]any{"type": "a"}}, "timeout": "xd"}), []string{`node "n": attribute "timeout" must be a duration (e.g. 30m, 14d)`}},
		{"async node ok", asyncType(), spec("async", map[string]any{"node": map[string]any{"type": "script", "code": "return {port: 'ok'}"}}), nil},
		{"async run ok", asyncType(), spec("async", map[string]any{"run": "task", "with": map[string]any{"a": "{{x}}"}}), nil},
		{"async neither", asyncType(), spec("async", map[string]any{}), []string{`node "n": exactly one of node and run is required`}},
		{"async both", asyncType(), spec("async", map[string]any{"run": "task", "node": map[string]any{"type": "script", "code": "x"}}), []string{`node "n": exactly one of node and run is required`}},
		{"async with on node", asyncType(), spec("async", map[string]any{"node": map[string]any{"type": "script", "code": "x"}, "with": map[string]any{}}), []string{`node "n": with is only accepted with run`}},
		{"async run unknown", asyncType(), spec("async", map[string]any{"run": "nope"}), []string{`node "n": run: workflow "nope" does not exist`}},
		{"async run with image", asyncType(), spec("async", map[string]any{"run": "imaged"}), []string{`node "n": run: workflow "imaged" sets sandbox.image, which a child in the sandbox of the parent cannot switch`}},
		{"async inner caches", asyncType(), spec("async", map[string]any{"node": map[string]any{"type": "shell", "cmd": "make", "sandbox": map[string]any{"caches": map[string]any{"cargo": "~/.cargo"}}}}), nil},
		{"async inner end", asyncType(), spec("async", map[string]any{"node": map[string]any{"type": "end"}}), []string{`node "n": node: type end is not accepted`}},
		{"async inner async", asyncType(), spec("async", map[string]any{"node": map[string]any{"type": "async", "run": "task"}}), []string{`node "n": node: type async is not accepted`}},
		{"async inner unknown type", asyncType(), spec("async", map[string]any{"node": map[string]any{"type": "nope"}}), []string{`node "n": node: unknown type "nope"`}},
		{"async inner image", asyncType(), spec("async", map[string]any{"node": map[string]any{"type": "script", "code": "x", "sandbox": map[string]any{"image": "big"}}}), []string{`node "n": node: sandbox.image is not accepted, the child runs in the sandbox of the parent`, `node "n": type script does not accept sandbox`}},
		{"async inner unknown key", asyncType(), spec("async", map[string]any{"node": map[string]any{"type": "script", "code": "x", "bogus": 1.0}}), []string{`node "n": unknown attribute "bogus" for type script`}},
		{"async concurrency ok queue", asyncType(), spec("async", map[string]any{"run": "task", "concurrency": map[string]any{"max": 2.0}}), nil},
		{"async concurrency ok cancel", asyncType(), spec("async", map[string]any{"run": "task", "concurrency": map[string]any{"max": 1.0, "on_limit": "cancel"}}), nil},
		{"async concurrency ok int", asyncType(), spec("async", map[string]any{"run": "task", "concurrency": map[string]any{"max": 3}}), nil},
		{"async concurrency unknown key", asyncType(), spec("async", map[string]any{"run": "task", "concurrency": map[string]any{"max": 1.0, "bogus": 1.0}}), []string{`node "n": concurrency: unknown key "bogus"`}},
		{"async concurrency missing max", asyncType(), spec("async", map[string]any{"run": "task", "concurrency": map[string]any{}}), []string{`node "n": concurrency: max is required`}},
		{"async concurrency max zero", asyncType(), spec("async", map[string]any{"run": "task", "concurrency": map[string]any{"max": 0.0}}), []string{`node "n": concurrency: max must be at least 1`}},
		{"async concurrency bad on_limit", asyncType(), spec("async", map[string]any{"run": "task", "concurrency": map[string]any{"max": 1.0, "on_limit": "drop"}}), []string{`node "n": concurrency: on_limit must be queue or cancel`}},
		{"async concurrency cancel max 2", asyncType(), spec("async", map[string]any{"run": "task", "concurrency": map[string]any{"max": 2.0, "on_limit": "cancel"}}), []string{`node "n": concurrency: on_limit cancel needs max 1`}},
		{"async unknown key", asyncType(), spec("async", map[string]any{"run": "task", "bogus": 1.0}), []string{`node "n": unknown attribute "bogus" for type async`}},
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
		{"agent ok", nodes.NewAgent(nil, ""), spec("agent", map[string]any{"role": "dev", "verdicts": []any{"approve", "changes"}, "session": "continue(impl)",
			"prompt": map[string]any{"file": "prompts/x.md", "with": map[string]any{}}, "result": map[string]any{"$ref": "schemas/plan.json"}}), nil},
		{"agent limit verdict", nodes.NewAgent(nil, ""), spec("agent", map[string]any{"prompt": "x", "verdicts": []any{"limit"}}), []string{`node "n": verdict "limit" is a reserved port name`}},
		{"agent needs role or prompt", nodes.NewAgent(nil, ""), spec("agent", map[string]any{}), []string{`node "n": agent needs role or prompt`}},
		{"agent bad", nodes.NewAgent(nil, ""), spec("agent", map[string]any{"role": "ghost", "verdicts": []any{"failed"}, "session": "resume(impl)",
			"result": map[string]any{"$ref": "schemas/none.json"}}), []string{
			`node "n": role file prompts/ghost.md does not exist`,
			`node "n": verdicts must be unique, non-empty and not "failed"`,
			`node "n": result $ref schemas/none.json does not exist`,
			`node "n": session must be continue(<agent node>) or continue(vars.<name>), got "resume(impl)"`,
		}},
		{"agent result reserved ref", nodes.NewAgent(nil, ""), spec("agent", map[string]any{"prompt": "x", "result": map[string]any{"$ref": "schemas/reserved.json"}}),
			[]string{`node "n": result schema declares fields set by orc: verdict, session_id`}},
		{"agent result reserved inline", nodes.NewAgent(nil, ""), spec("agent", map[string]any{"prompt": "x",
			"result": map[string]any{"type": "object", "properties": map[string]any{"worker": map[string]any{}}}}),
			[]string{`node "n": result schema declares fields set by orc: worker`}},
		{"agent result broken ref", nodes.NewAgent(nil, ""), spec("agent", map[string]any{"prompt": "x", "result": map[string]any{"$ref": "schemas/broken.json"}}),
			[]string{`node "n": result $ref schemas/broken.json: unexpected end of JSON input`}},
		{"agent continue missing", nodes.NewAgent(nil, ""), spec("agent", map[string]any{"prompt": "x", "session": "continue(ghost)"}), []string{`node "n": continue(ghost): node does not exist`}},
		{"agent continue non agent", nodes.NewAgent(nil, ""), spec("agent", map[string]any{"prompt": "x", "session": "continue(chk)"}), []string{`node "n": continue(chk): node is shell, not agent`}},
		{"agent continue self", nodes.NewAgent(nil, ""), spec("agent", map[string]any{"prompt": "x", "session": "continue(n)"}), []string{`node "n": continue(n) must point to another agent node`}},
		{"agent prompt map bad", nodes.NewAgent(nil, ""), spec("agent", map[string]any{"prompt": map[string]any{"file": "prompts/none.md", "with": 1.0, "extra": 1.0}}), []string{
			`node "n": unknown prompt key "extra"`,
			`node "n": prompt file prompts/none.md does not exist`,
			`node "n": prompt.with must be a mapping`,
		}},
		{"agent prompt map without file", nodes.NewAgent(nil, ""), spec("agent", map[string]any{"prompt": map[string]any{}}), []string{`node "n": prompt.file must be a string`}},
		{"agent prompt wrong type", nodes.NewAgent(nil, ""), spec("agent", map[string]any{"prompt": 1.0}), []string{`node "n": prompt must be a string or {file, with}`}},
		{"shell run", nodes.NewShell(), spec("shell", map[string]any{"run": "validate", "timeout": "1h"}), nil},
		{"shell neither", nodes.NewShell(), spec("shell", map[string]any{}), []string{`node "n": exactly one of run and cmd is required`}},
		{"shell bad run", nodes.NewShell(), spec("shell", map[string]any{"run": "lint"}), []string{`node "n": run must be validate or setup, got "lint"`}},
		{"shell env ok", nodes.NewShell(), spec("shell", map[string]any{"cmd": "x", "env": map[string]any{"BASE_REF": "{{input.base}}"}}), nil},
		{"shell env not a mapping", nodes.NewShell(), spec("shell", map[string]any{"cmd": "x", "env": "A=1"}), []string{`node "n": attribute "env" must be a mapping`}},
		{"shell env non-string", nodes.NewShell(), spec("shell", map[string]any{"cmd": "x", "env": map[string]any{"N": 1.0}}), []string{`node "n": env value of "N" must be a string`}},
		{"shell env reserved", nodes.NewShell(), spec("shell", map[string]any{"cmd": "x", "env": map[string]any{"ORC_WORKSPACE": "/x"}}), []string{`node "n": env name "ORC_WORKSPACE" is reserved: names starting with ORC_ are not allowed`}},
		{"declared unknown attr", nodes.NewGitPush(), spec("git.push", map[string]any{"msg": "x"}), []string{`node "n": unknown attribute "msg" for type git.push`}},
		{"declared required", nodes.NewJiraComment(jdef("jira.comment"), nil), spec("jira.comment", map[string]any{}), []string{`node "n": missing required attribute "body"`}},
		{"declared list attr", nodes.NewGitHubPR(ghdef("github.pr"), nil, nil, nil, nil), spec("github.pr", map[string]any{"labels": []any{"a"}}), nil},
		{"rebase ok", nodes.NewGitRebase(), spec("git.rebase", map[string]any{"onto": "feature/x", "message": "m"}), nil},
		{"rebase missing", nodes.NewGitRebase(), spec("git.rebase", map[string]any{"onto": 1}), []string{`node "n": missing required attribute "message"`, `node "n": attribute "onto" must be a string`}},
		{"tag ok", nodes.NewGitTag(), spec("git.tag", map[string]any{"name": "v1", "target": "main", "message": "m"}), nil},
		{"tag no name", nodes.NewGitTag(), spec("git.tag", map[string]any{"target": "main"}), []string{`node "n": missing required attribute "name"`}},
		{"tag target type", nodes.NewGitTag(), spec("git.tag", map[string]any{"name": "v1", "target": 1}), []string{`node "n": attribute "target" must be a string`}},
		{"push force", nodes.NewGitPush(), spec("git.push", map[string]any{"force": true}), nil},
		{"push force type", nodes.NewGitPush(), spec("git.push", map[string]any{"force": "yes"}), []string{`node "n": attribute "force" must be true or false`}},
		{"agent tools ok", nodes.NewAgent(nil, ""), spec("agent", map[string]any{"prompt": "p", "tools": map[string]any{"x.y": map[string]any{"a": "{{input.a}}"}}}), nil},
		{"agent tools not a mapping", nodes.NewAgent(nil, ""), spec("agent", map[string]any{"prompt": "p", "tools": []any{"x"}}), []string{`node "n": attribute "tools" must be a mapping`}},
		{"agent tool not a mapping", nodes.NewAgent(nil, ""), spec("agent", map[string]any{"prompt": "p", "tools": map[string]any{"x": "y"}}), []string{`node "n": tool "x" must be a mapping of parameters`}},
		{"agent model", nodes.NewAgent(nil, ""), spec("agent", map[string]any{"prompt": "p", "model": 1}), []string{`node "n": attribute "model" must be a string`}},
		{"agent commit", nodes.NewAgent(nil, ""), spec("agent", map[string]any{"prompt": "p", "commit": 1}), []string{`node "n": attribute "commit" must be a string`}},
		{"sync-base no from", nodes.NewGitSyncBase(), spec("git.sync-base", map[string]any{"from": "x"}), []string{`node "n": unknown attribute "from" for type git.sync-base`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, messages(tt.typ.Validate(tt.spec, vc(t))))
		})
	}
}

func TestWorkspaceOnlyOnWorkerTypes(t *testing.T) {
	ws := map[string]any{"repo": "org/api"}
	for _, typ := range []core.NodeType{nodes.NewEnd(), nodes.NewWait(), nodes.NewJiraComment(jdef("jira.comment"), nil), nodes.NewGitHubComment(ghdef("github.comment"), nil), nodes.NewGitHubMerge(ghdef("github.merge"), nil, nil, nil, nil)} {
		s := spec("x", map[string]any{"event": []any{map[string]any{"type": "e"}}, "body": "b", "target": "t", "pr": "1"})
		s.Workspace = ws
		require.Contains(t, messages(typ.Validate(s, vc(t))), `node "n": type x does not accept workspace`)
	}
	for _, typ := range []core.NodeType{nodes.NewGitPush(), nodes.NewGitSyncBase(), nodes.NewGitHubPR(ghdef("github.pr"), nil, nil, nil, nil)} {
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
		{"agent verdicts", nodes.NewAgent(nil, ""), spec("agent", map[string]any{"verdicts": []any{"approve", "changes"}}), []string{"approve", "changes", "failed"}},
		{"agent done", nodes.NewAgent(nil, ""), spec("agent", nil), []string{"done", "failed"}},
		{"shell", nodes.NewShell(), spec("shell", nil), []string{"pass", "fail", "failed"}},
		{"git.sync-base", nodes.NewGitSyncBase(), spec("x", nil), []string{"up-to-date", "merged", "conflict", "failed"}},
		{"git.push", nodes.NewGitPush(), spec("x", nil), []string{"done", "failed"}},
		{"git.tag", nodes.NewGitTag(), spec("x", nil), []string{"done", "failed"}},
		{"git.rebase", nodes.NewGitRebase(), spec("x", nil), []string{"up-to-date", "rebased", "conflict", "failed"}},
		{"github.pr", nodes.NewGitHubPR(ghdef("github.pr"), nil, nil, nil, nil), spec("x", nil), []string{"done", "failed"}},
		{"github.comment", nodes.NewGitHubComment(ghdef("github.comment"), nil), spec("x", nil), []string{"done", "failed"}},
		{"github.merge", nodes.NewGitHubMerge(ghdef("github.merge"), nil, nil, nil, nil), spec("x", nil), []string{"done", "failed"}},
		{"jira.comment", nodes.NewJiraComment(jdef("jira.comment"), nil), spec("x", nil), []string{"done", "failed"}},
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
	declared(t, nodes.Wait{}.Definition(), out.Output)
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

func TestWaitSetExecute(t *testing.T) {
	ctrl := gomock.NewController(t)
	d := mocks.NewMockDurable(ctrl)
	passThrough(d)
	ev := mocks.NewMockEvaluator(ctrl)
	waiter := mocks.NewMockEventWaiter(ctrl)
	entries := []any{
		map[string]any{"type": "a", "set": map[string]any{"x": "{{event.type}}"}},
		map[string]any{"type": "b", "set": map[string]any{"y": "{{event.type}}"}},
	}
	ev.EXPECT().Render(gomock.Any(), gomock.Any(), []any{map[string]any{"type": "a"}, map[string]any{"type": "b"}}).Return([]any{map[string]any{"type": "a"}, map[string]any{"type": "b"}}, nil).Times(2)
	ev.EXPECT().Render(gomock.Any(), gomock.Any(), map[string]any{"x": "{{event.type}}"}).DoAndReturn(
		func(_ context.Context, env core.EvalEnv, _ any) (any, error) {
			require.Equal(t, "a", env.Scope["event"].(map[string]any)["type"])
			return map[string]any{"x": "a"}, nil
		})
	waiter.EXPECT().Wait(gomock.Any(), d, gomock.Any()).Return(core.WaitResult{Event: core.Event{Type: "a"}}, nil)
	x := core.ExecContext{WorkflowRun: core.RunInput{WorkflowRunID: "i"}, Node: "w", Number: 1, Prefix: "w#1", Durable: d, Eval: ev, Events: waiter}
	out, err := nodes.NewWait().Execute(context.Background(), x, spec("wait", map[string]any{"event": entries}))
	require.NoError(t, err)
	require.Equal(t, "a", out.Port)
	require.Equal(t, map[string]any{"x": "a"}, out.Vars, "only the taken entry sets")

	ev.EXPECT().Render(gomock.Any(), gomock.Any(), map[string]any{"y": "{{event.type}}"}).Return(nil, errors.New("bad set"))
	waiter.EXPECT().Wait(gomock.Any(), d, gomock.Any()).Return(core.WaitResult{Event: core.Event{Type: "b"}}, nil)
	out, err = nodes.NewWait().Execute(context.Background(), x, spec("wait", map[string]any{"event": entries}))
	require.NoError(t, err)
	require.Equal(t, "failed", out.Port)
	require.Contains(t, out.Output["error"], "bad set")
	require.Nil(t, out.Vars)
}

func TestWaitPriorityExecute(t *testing.T) {
	ctrl := gomock.NewController(t)
	d := mocks.NewMockDurable(ctrl)
	passThrough(d)
	ev := mocks.NewMockEvaluator(ctrl)
	waiter := mocks.NewMockEventWaiter(ctrl)
	entries := []any{
		map[string]any{"type": "a", "priority": 3.0},
		map[string]any{"type": "b", "priority": "{{event.data.n}}"},
		map[string]any{"type": "c"},
	}
	ev.EXPECT().Render(gomock.Any(), gomock.Any(), []any{
		map[string]any{"type": "a"}, map[string]any{"type": "b"}, map[string]any{"type": "c"},
	}).Return([]any{map[string]any{"type": "a"}, map[string]any{"type": "b"}, map[string]any{"type": "c"}}, nil)
	ev.EXPECT().Render(gomock.Any(), gomock.Any(), "{{event.data.n}}").Return("7", nil)
	ev.EXPECT().Render(gomock.Any(), gomock.Any(), "{{event.data.n}}").Return("x", nil)
	waiter.EXPECT().Wait(gomock.Any(), d, gomock.Any()).DoAndReturn(func(_ context.Context, _ core.Durable, req core.WaitRequest) (core.WaitResult, error) {
		require.NotNil(t, req.Priority)
		n, err := req.Priority(core.Event{Type: "a"})
		require.NoError(t, err)
		require.Equal(t, 3, n)
		n, err = req.Priority(core.Event{Type: "b"})
		require.NoError(t, err)
		require.Equal(t, 7, n)
		n, err = req.Priority(core.Event{Type: "c"})
		require.NoError(t, err)
		require.Zero(t, n)
		_, err = req.Priority(core.Event{Type: "b"})
		require.ErrorContains(t, err, "event[1] b")
		return core.WaitResult{Event: core.Event{Type: "a"}}, nil
	})
	x := core.ExecContext{WorkflowRun: core.RunInput{WorkflowRunID: "i"}, Node: "w", Number: 1, Prefix: "w#1", Durable: d, Eval: ev, Events: waiter}
	_, err := nodes.NewWait().Execute(context.Background(), x, spec("wait", map[string]any{"event": entries}))
	require.NoError(t, err)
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
			declared(t, nodes.Script{}.Definition(), out.Output)
		})
	}
}

func TestEndExecute(t *testing.T) {
	out, err := nodes.NewEnd().Execute(context.Background(), core.ExecContext{}, spec("end", nil))
	require.NoError(t, err)
	require.Equal(t, core.WorkflowRunSuccess, out.Final.Status)
	declared(t, nodes.End{}.Definition(), out.Output)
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
	maps.EXPECT().Upsert(gomock.Any(), gomock.Any()).Return(nil).Times(3)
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
			maps.EXPECT().Upsert(gomock.Any(), gomock.Any()).Return(nil).Times(3)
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
	require.Equal(t, []string{"done", "failed", "limit"}, nodes.NewAgent(nil, "").Ports(limited))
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
			maps.EXPECT().Upsert(gomock.Any(), gomock.Any()).Return(nil).Times(3)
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

func TestWaitExecuteBatch(t *testing.T) {
	ctrl := gomock.NewController(t)
	d := mocks.NewMockDurable(ctrl)
	passThrough(d)
	ev := mocks.NewMockEvaluator(ctrl)
	entries := []any{map[string]any{"type": "e"}}
	ev.EXPECT().Render(gomock.Any(), gomock.Any(), entries).Return(entries, nil)
	waiter := mocks.NewMockEventWaiter(ctrl)
	x := core.ExecContext{WorkflowRun: core.RunInput{WorkflowRunID: "i"}, Node: "w", Number: 1, Prefix: "w#1", Durable: d, Eval: ev, Events: waiter}
	waiter.EXPECT().Wait(gomock.Any(), d, gomock.Any()).DoAndReturn(func(_ context.Context, _ core.Durable, req core.WaitRequest) (core.WaitResult, error) {
		require.Equal(t, &core.WaitBatch{Max: 3, Quiet: 30 * time.Second, MaxDelay: 5 * time.Minute}, req.Batch)
		return core.WaitResult{Event: core.Event{Type: "e"}}, nil
	})
	_, err := nodes.NewWait().Execute(context.Background(), x, spec("wait", map[string]any{
		"event": entries, "batch": map[string]any{"max": 3.0, "quiet": "30s", "max_delay": "5m"}}))
	require.NoError(t, err)
}

func TestCoreDefinitions(t *testing.T) {
	defs := nodes.CoreDefinitions()
	var types []string
	for _, d := range defs.Nodes {
		types = append(types, d.Type)
		require.NotEmpty(t, d.Summary, d.Type)
		require.NotEmpty(t, d.Where, d.Type)
		require.NotNil(t, d.Prose, d.Type)
		require.NotEmpty(t, d.Prose(), d.Type)
		for _, k := range d.Keys {
			require.NotEmpty(t, k.Meaning, d.Type+"."+k.Name)
		}
	}
	require.Equal(t, []string{"agent", "shell", "script", "map", "async", "wait", "end", "git.push", "git.rebase", "git.sync-base", "git.tag"}, types)
}

// declared fails when the output has a key the definition does not declare.
func declared(t *testing.T, def core.NodeDef, out map[string]any) {
	t.Helper()
	known := map[string]bool{}
	for _, f := range def.Outputs {
		known[f.Name] = true
	}
	for k := range out {
		require.True(t, known[k], "%s output key %q is not declared", def.Type, k)
	}
}

// TestPortsAreDeclared checks that the code ports stay within the declared
// ones; a name from the spec (verdict, key of on, event type) stands for its
// placeholder.
func TestPortsAreDeclared(t *testing.T) {
	withLimit := spec("agent", map[string]any{"verdicts": []any{"approve"}})
	withLimit.On = map[string]string{"limit": "x"}
	scr := spec("script", nil)
	scr.On = map[string]string{"ok": "x", "failed": "y"}
	tests := []struct {
		def     core.NodeDef
		typ     core.NodeType
		spec    core.NodeSpec
		dynamic []string
	}{
		{nodes.Agent{}.Definition(), nodes.NewAgent(nil, ""), spec("agent", nil), nil},
		{nodes.Agent{}.Definition(), nodes.NewAgent(nil, ""), withLimit, []string{"approve"}},
		{nodes.Script{}.Definition(), nodes.NewScript(), scr, []string{"ok"}},
		{nodes.Wait{}.Definition(), nodes.NewWait(), spec("wait", map[string]any{"event": []any{map[string]any{"type": "a.b"}}, "timeout": "1h"}), []string{"a.b"}},
	}
	for _, tt := range tests {
		known := map[string]bool{}
		for _, p := range tt.def.PortNames() {
			known[p] = true
		}
		for _, p := range tt.typ.Ports(tt.spec) {
			require.True(t, known[p] || slices.Contains(tt.dynamic, p), "%s port %q is not declared", tt.def.Type, p)
		}
	}
	for _, typ := range []core.NodeType{nodes.NewShell(), nodes.NewEnd(), nodes.NewMap(nil, nil), nodes.NewGitPush(), nodes.NewGitRebase(), nodes.NewGitSyncBase(), nodes.NewGitTag()} {
		def := typ.(interface{ Definition() core.NodeDef }).Definition()
		require.ElementsMatch(t, def.PortNames(), typ.Ports(spec(def.Type, nil)))
	}
}

// jdef returns the definition the jira plugin gives a node type.
func jdef(typ string) core.NodeDef {
	for _, d := range jira.Plugin().Offline(nil).Definitions.Nodes {
		if d.Type == typ {
			return d
		}
	}
	panic("no definition for " + typ)
}

// ghdef returns the definition the github plugin gives a node type.
func ghdef(typ string) core.NodeDef {
	for _, d := range github.Plugin().Offline(nil).Definitions.Nodes {
		if d.Type == typ {
			return d
		}
	}
	panic("no definition for " + typ)
}

// sldef returns the definition the slack plugin gives a node type.
func sldef(typ string) core.NodeDef { return pluginDef(slack.Plugin().Offline(nil).Definitions, typ) }

// dcdef returns the definition the discord plugin gives a node type.
func dcdef(typ string) core.NodeDef { return pluginDef(discord.Plugin().Offline(nil).Definitions, typ) }

func pluginDef(c core.Definitions, typ string) core.NodeDef {
	for _, d := range c.Nodes {
		if d.Type == typ {
			return d
		}
	}
	panic("no definition for " + typ)
}

func TestWaitMarksAsyncFinishedWhole(t *testing.T) {
	ctrl := gomock.NewController(t)
	d := mocks.NewMockDurable(ctrl)
	passThrough(d)
	ev := mocks.NewMockEvaluator(ctrl)
	waiter := mocks.NewMockEventWaiter(ctrl)
	started := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	filters := []any{
		map[string]any{"type": "async.finished", "match": map[string]any{"node": "qa"}},
		map[string]any{"type": "github.pr_merged"},
	}
	ev.EXPECT().Render(gomock.Any(), gomock.Any(), filters).Return(filters, nil)
	waiter.EXPECT().Wait(gomock.Any(), d, gomock.Any()).DoAndReturn(func(_ context.Context, _ core.Durable, req core.WaitRequest) (core.WaitResult, error) {
		require.Equal(t, started, req.RunStartedAt)
		require.Equal(t, []core.EventFilter{
			{Type: "async.finished", Match: map[string]any{"node": "qa"}, Whole: true},
			{Type: "github.pr_merged"},
		}, req.Events)
		return core.WaitResult{Event: core.Event{Type: "github.pr_merged"}}, nil
	})
	x := core.ExecContext{WorkflowRun: core.RunInput{WorkflowRunID: "i"}, Node: "w", Number: 1, Prefix: "w#1", RunStartedAt: started, Durable: d, Eval: ev, Events: waiter}
	_, err := nodes.NewWait().Execute(context.Background(), x, spec("wait", map[string]any{"event": filters}))
	require.NoError(t, err)
}

// asyncType returns the async node type over a registry of script and agent-less types.
func asyncType() *nodes.Async {
	reg := core.NewRegistry[core.NodeType]()
	_ = reg.Register("script", nodes.NewScript())
	_ = reg.Register("shell", nodes.NewShell())
	_ = reg.Register("end", nodes.NewEnd())
	return nodes.NewAsync(storemem.NewWorkflows(), reg)
}

func TestAsyncExecuteTwiceStartsOneChild(t *testing.T) {
	for _, tt := range []struct {
		name  string
		attrs map[string]any
	}{
		{"node", map[string]any{"node": map[string]any{"type": "script", "code": "x"}}},
		{"run", map[string]any{"run": "task"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			d := mocks.NewMockDurable(ctrl)
			passThrough(d)
			var started []core.RunInput
			d.EXPECT().StartChild(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, in core.RunInput) error {
				started = append(started, in)
				return nil
			}).Times(2)
			ev := mocks.NewMockEvaluator(ctrl)
			ev.EXPECT().Render(gomock.Any(), gomock.Any(), gomock.Any()).Return(map[string]any{}, nil).AnyTimes()
			defs := storemem.NewWorkflows()
			require.NoError(t, defs.Put(context.Background(), core.Workflow{Name: "task", Hash: "task-h"}))
			reg := core.NewRegistry[core.NodeType]()
			require.NoError(t, reg.Register("script", nodes.NewScript()))
			a := nodes.NewAsync(defs, reg)
			x := core.ExecContext{
				WorkflowRun: core.RunInput{WorkflowRunID: "p"}, Workflow: core.Workflow{Name: "wf", Hash: "wf-h"},
				Node: "bg", Number: 1, Prefix: "bg#1", Durable: d, Eval: ev,
			}
			sp := spec("async", tt.attrs)
			sp.ID = "bg"
			first, err := a.Execute(context.Background(), x, sp)
			require.NoError(t, err)
			second, err := a.Execute(context.Background(), x, sp)
			require.NoError(t, err)
			require.Equal(t, first, second)
			require.Equal(t, "p/bg/1", first.Output["workflow_run_id"])
			require.Len(t, started, 2)
			require.Equal(t, started[0], started[1], "same child id and hash")
			if tt.name == "node" {
				w, err := defs.Latest(context.Background(), "wf/bg")
				require.NoError(t, err)
				require.Equal(t, started[0].WorkflowHash, w.Hash)
			}
		})
	}
}

func TestAsyncConcurrencyInRunInput(t *testing.T) {
	for _, tt := range []struct {
		name  string
		attrs map[string]any
	}{
		{"node", map[string]any{"node": map[string]any{"type": "script", "code": "x"}}},
		{"run", map[string]any{"run": "task"}},
	} {
		for _, withConc := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/%v", tt.name, withConc), func(t *testing.T) {
				ctrl := gomock.NewController(t)
				d := mocks.NewMockDurable(ctrl)
				passThrough(d)
				var got core.RunInput
				d.EXPECT().StartChild(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, in core.RunInput) error {
					got = in
					return nil
				})
				ev := mocks.NewMockEvaluator(ctrl)
				ev.EXPECT().Render(gomock.Any(), gomock.Any(), gomock.Any()).Return(map[string]any{}, nil).AnyTimes()
				defs := storemem.NewWorkflows()
				require.NoError(t, defs.Put(context.Background(), core.Workflow{Name: "task", Hash: "task-h"}))
				reg := core.NewRegistry[core.NodeType]()
				require.NoError(t, reg.Register("script", nodes.NewScript()))
				x := core.ExecContext{
					WorkflowRun: core.RunInput{WorkflowRunID: "p"}, Workflow: core.Workflow{Name: "wf", Hash: "wf-h"},
					Node: "bg", Number: 1, Prefix: "bg#1", Durable: d, Eval: ev,
				}
				attrs := map[string]any{}
				for k, v := range tt.attrs {
					attrs[k] = v
				}
				if withConc {
					attrs["concurrency"] = map[string]any{"max": 2.0}
				}
				sp := spec("async", attrs)
				sp.ID = "bg"
				_, err := nodes.NewAsync(defs, reg).Execute(context.Background(), x, sp)
				require.NoError(t, err)
				if withConc {
					require.Equal(t, &core.Concurrency{Max: 2, OnLimit: core.ConcurrencyQueue, Partition: "p/bg"}, got.Concurrency)
				} else {
					require.Nil(t, got.Concurrency)
				}
			})
		}
	}
}

func TestMapRecordsItemBeforeStartingChild(t *testing.T) {
	for _, fail := range []error{errors.New("host down"), core.ErrInterrupted} {
		t.Run(fail.Error(), func(t *testing.T) {
			ctrl := gomock.NewController(t)
			d := mocks.NewMockDurable(ctrl)
			passThrough(d)
			ev := mocks.NewMockEvaluator(ctrl)
			ev.EXPECT().Render(gomock.Any(), gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, env core.EvalEnv, v any) (any, error) {
				if v == "{{items}}" {
					return []any{"a"}, nil
				}
				if v == "{{item}}" {
					return env.Scope["item"], nil
				}
				return v, nil
			}).AnyTimes()
			var stored []core.MapItem
			maps := mocks.NewMockMapStore(ctrl)
			maps.EXPECT().Get(gomock.Any(), gomock.Any(), "m").Return(core.MapExpansion{}, core.ErrNotFound)
			maps.EXPECT().Upsert(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, e core.MapExpansion) error {
				stored = append([]core.MapItem(nil), e.Items...)
				return nil
			}).AnyTimes()
			defs := mocks.NewMockWorkflowStore(ctrl)
			defs.EXPECT().Latest(gomock.Any(), "task").Return(core.Workflow{Hash: "h"}, nil)
			s := spec("map", map[string]any{"items": "{{items}}", "key": "{{item}}", "run": "task"})
			s.ID = "m"
			x := core.ExecContext{WorkflowRun: core.RunInput{WorkflowRunID: "i"}, Prefix: "m#1", Durable: d, Eval: ev, Env: core.EvalEnv{Scope: map[string]any{}},
				Interrupted: func(context.Context) (bool, error) { return false, nil }}
			d.EXPECT().StartChild(gomock.Any(), gomock.Any()).DoAndReturn(func(context.Context, core.RunInput) error {
				require.Len(t, stored, 1)
				require.Equal(t, core.MapItemRunning, stored[0].Status)
				require.Equal(t, 1, stored[0].Attempt)
				require.Equal(t, "i/m/a", stored[0].ChildID)
				return fail
			})
			_, err := nodes.NewMap(maps, defs).Execute(context.Background(), x, s)
			require.ErrorIs(t, err, fail)
			if errors.Is(fail, core.ErrInterrupted) {
				require.Equal(t, core.MapItemRunning, stored[0].Status)
				return
			}
			require.Equal(t, core.MapItemPending, stored[0].Status)
			require.Equal(t, 0, stored[0].Attempt)
			require.Empty(t, stored[0].ChildID)
		})
	}
}

// fddef returns the definition the feed plugin gives a node type.
func fddef(typ string) core.NodeDef { return pluginDef(feed.Plugin().Offline(nil).Definitions, typ) }
