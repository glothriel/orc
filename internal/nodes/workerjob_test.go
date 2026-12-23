package nodes_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"orc/internal/core"
	"orc/internal/core/mocks"
	"orc/internal/expr"
	"orc/internal/nodes"
)

type fixedContract struct{ err error }

func (f fixedContract) Render(verdicts []string) (string, error) {
	return "CONTRACT " + jsonString(verdicts), f.err
}

func jsonString(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func execCtx(t *testing.T, jobs core.JobDispatcher) core.ExecContext {
	t.Helper()
	d := mocks.NewMockDurable(gomock.NewController(t))
	passThrough(d)
	return core.ExecContext{
		WorkflowRun: core.RunInput{WorkflowRunID: "i"}, Node: "n", Number: 2, Prefix: "n#2",
		Workflow: core.Workflow{
			Workspace: map[string]any{"repo": "org/api", "branch": "bot/{{input.issue}}", "from": "main"},
			Files: map[string]string{
				"prompts/dev.md":    "You are a developer.",
				"prompts/task.md":   "Task: {{task}} for {{input.issue}}",
				"schemas/plan.json": `{"type":"object","properties":{"spec":{"type":"string"}}}`,
				"schemas/bad.json":  `{`,
			},
		},
		Env: core.EvalEnv{Scope: map[string]any{
			"input": map[string]any{"issue": "ABC-1"},
			"nodes": map[string]any{"impl": map[string]any{"session_id": "s-1", "worker": "e1"}, "half": map[string]any{"session_id": "s-2"}},
			"vars":  map[string]any{"qa": map[string]any{"session_id": "s-7", "worker": "e7"}, "part": map[string]any{"session_id": "s-8"}},
		}},
		Durable: d, Jobs: jobs, Eval: expr.New(0),
	}
}

func TestWorkerJobNodes(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name       string
		typ        core.NodeType
		spec       core.NodeSpec
		wantKind   string
		wantParams string
		res        core.JobResult
		wantPort   string
	}{
		{"shell run pass", nodes.NewShell(), spec("shell", map[string]any{"run": "validate", "timeout": "1m"}), "shell",
			`{"run":"validate","timeout_s":60}`, core.JobResult{Status: core.JobOK, Port: "pass"}, "pass"},
		{"shell cmd fail", nodes.NewShell(), spec("shell", map[string]any{"cmd": "make {{input.issue}}"}), "shell",
			`{"cmd":"make ABC-1","timeout_s":1800}`, core.JobResult{Status: core.JobFailed, Port: "fail"}, "fail"},
		{"shell env", nodes.NewShell(), spec("shell", map[string]any{"cmd": "make", "env": map[string]any{"BASE_REF": "origin/{{input.issue}}"}}), "shell",
			`{"cmd":"make","env":{"BASE_REF":"origin/ABC-1"},"timeout_s":1800}`, core.JobResult{Status: core.JobOK, Port: "pass"}, "pass"},
		{"shell error", nodes.NewShell(), spec("shell", map[string]any{"run": "setup"}), "shell",
			`{"run":"setup","timeout_s":1800}`, core.JobResult{Status: core.JobError, Error: "worker lost"}, "failed"},
		{"sync merged", nodes.NewGitSyncBase(), spec("git.sync-base", nil), "git.sync-base", `{}`,
			core.JobResult{Status: core.JobOK, Port: "merged"}, "merged"},
		{"sync default port", nodes.NewGitSyncBase(), spec("git.sync-base", nil), "git.sync-base", `{}`,
			core.JobResult{Status: core.JobOK}, "up-to-date"},
		{"sync conflict", nodes.NewGitSyncBase(), spec("git.sync-base", nil), "git.sync-base",
			`{}`, core.JobResult{Status: core.JobOK, Port: "conflict"}, "conflict"},
		{"push default message", nodes.NewGitPush(), spec("git.push", nil), "git.push", `{"message":"n#2","force":false}`,
			core.JobResult{Status: core.JobOK, Output: map[string]any{"sha": "abc"}}, "done"},
		{"push force", nodes.NewGitPush(), spec("git.push", map[string]any{"force": true}), "git.push", `{"message":"n#2","force":true}`,
			core.JobResult{Status: core.JobOK}, "done"},
		{"tag", nodes.NewGitTag(), spec("git.tag", map[string]any{"name": "v{{input.issue}}", "message": "m"}), "git.tag",
			`{"name":"vABC-1","message":"m"}`, core.JobResult{Status: core.JobOK, Output: map[string]any{"name": "vABC-1"}}, "done"},
		{"rebase conflict", nodes.NewGitRebase(), spec("git.rebase", map[string]any{"onto": "feature/{{input.issue}}", "message": "{{input.issue}}: task"}), "git.rebase",
			`{"onto":"feature/ABC-1","message":"ABC-1: task"}`, core.JobResult{Status: core.JobOK, Port: "conflict", Output: map[string]any{"conflicts": []any{"a.go"}}}, "conflict"},
		{"rebase default port", nodes.NewGitRebase(), spec("git.rebase", map[string]any{"onto": "f", "message": "m"}), "git.rebase",
			`{"onto":"f","message":"m"}`, core.JobResult{Status: core.JobOK}, "rebased"},
		{"push failed", nodes.NewGitPush(), spec("git.push", map[string]any{"message": "for {{input.issue}}"}), "git.push", `{"message":"for ABC-1","force":false}`,
			core.JobResult{Status: core.JobFailed}, "failed"},
		{"status unknown", nodes.NewGitPush(), spec("git.push", nil), "git.push", `{"message":"n#2","force":false}`,
			core.JobResult{Status: "weird"}, "failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			jobs := mocks.NewMockJobDispatcher(gomock.NewController(t))
			jobs.EXPECT().Run(gomock.Any(), gomock.Any(), gomock.Any()).
				DoAndReturn(func(_ context.Context, _ core.Durable, req core.JobRequest) (core.JobResult, error) {
					require.Equal(t, "i/n/2", req.ID)
					require.Equal(t, tt.wantKind, req.Kind)
					require.Equal(t, core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "bot/ABC-1", From: "main"}}}, req.Workspace)
					require.JSONEq(t, tt.wantParams, string(req.Params))
					return tt.res, nil
				})
			out, err := tt.typ.Execute(ctx, execCtx(t, jobs), tt.spec)
			require.NoError(t, err)
			require.Equal(t, tt.wantPort, out.Port)
			if d, ok := tt.typ.(interface{ Definition() core.NodeDef }); ok {
				declared(t, d.Definition(), out.Output)
			}
			if tt.res.Status != core.JobOK && tt.res.Status != core.JobFailed {
				require.NotEmpty(t, out.Output["error"])
			}
		})
	}
}

func TestWorkspaceResolution(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name    string
		def     map[string]any
		node    map[string]any
		want    core.WorkspaceRef
		wantErr string
	}{
		{"node override", map[string]any{"repo": "org/api", "branch": "a"}, map[string]any{"branch": "b"}, core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "b"}}}, ""},
		{"read-only repos", map[string]any{"repos": "{{['org/a', 'org/b']}}", "mode": "read-only"}, nil, core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/a", ReadOnly: true}, {Repo: "org/b", ReadOnly: true}}}, ""},
		{"none", nil, nil, core.WorkspaceRef{}, "no workspace"},
		{"no branch", map[string]any{"repo": "org/a"}, nil, core.WorkspaceRef{}, "branch is required"},
		{"bad repos", map[string]any{"repos": "{{1}}"}, nil, core.WorkspaceRef{}, "must render to a list"},
		{"render error", map[string]any{"repo": "{{nope}}"}, nil, core.WorkspaceRef{}, "render job"},
		{"mixed entries", nil, map[string]any{"repos": []any{
			map[string]any{"repo": "org/specs", "branch": "spec/1"},
			"org/api",
			map[string]any{"repo": "org/web", "branch": "f", "mode": "read-only"},
		}}, core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/specs", Branch: "spec/1"}, {Repo: "org/api", ReadOnly: true}, {Repo: "org/web", Branch: "f", ReadOnly: true}}}, ""},
		{"entries from a template", nil, map[string]any{"repos": "{{[{repo: 'org/specs', branch: 'spec/1'}].concat(['org/a', 'org/b'])}}"},
			core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/specs", Branch: "spec/1"}, {Repo: "org/a", ReadOnly: true}, {Repo: "org/b", ReadOnly: true}}}, ""},
		{"repo and repos", nil, map[string]any{"repo": "org/specs", "branch": "s", "from": "main", "repos": []any{"org/api"}},
			core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/specs", Branch: "s", From: "main"}, {Repo: "org/api", ReadOnly: true}}}, ""},
		{"mode applies to entries", nil, map[string]any{"mode": "read-only", "repos": []any{map[string]any{"repo": "org/a", "branch": "b"}}},
			core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/a", Branch: "b", ReadOnly: true}}}, ""},
		{"node repos replace the workflow's repo", map[string]any{"repo": "org/api", "branch": "a", "from": "main"}, map[string]any{"repos": []any{"org/web"}},
			core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/web", ReadOnly: true}}}, ""},
		{"node repo replaces the workflow's repos", map[string]any{"repos": []any{"org/web"}, "mode": "read-only"}, map[string]any{"repo": "org/api", "branch": "a"},
			core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "a", ReadOnly: true}}}, ""},
		{"snapshot mode", nil, map[string]any{"mode": "snapshot", "repo": "org/a", "branch": "b"},
			core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/a", Branch: "b", ReadOnly: true, Snapshot: true}}}, ""},
		{"snapshot entry", nil, map[string]any{"repos": []any{map[string]any{"repo": "org/a", "mode": "snapshot"}}},
			core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/a", ReadOnly: true, Snapshot: true}}}, ""},
		{"snapshot string entry", nil, map[string]any{"mode": "snapshot", "repos": []any{"org/a"}},
			core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/a", ReadOnly: true, Snapshot: true}}}, ""},
		{"bad workspace mode", nil, map[string]any{"mode": "rw", "repos": []any{"org/a"}}, core.WorkspaceRef{}, "mode must be read-only or snapshot"},
		{"writable entry without branch", nil, map[string]any{"repos": []any{map[string]any{"repo": "org/a"}}}, core.WorkspaceRef{}, "needs a branch"},
		{"from without branch", nil, map[string]any{"repos": []any{map[string]any{"repo": "org/a", "mode": "read-only", "from": "x"}}}, core.WorkspaceRef{}, "from needs a branch"},
		{"entry without repo", nil, map[string]any{"repos": []any{map[string]any{"branch": "b"}}}, core.WorkspaceRef{}, "repo is required"},
		{"entry bad mode", nil, map[string]any{"repos": []any{map[string]any{"repo": "org/a", "branch": "b", "mode": "rw"}}}, core.WorkspaceRef{}, "mode must be read-only"},
		{"entry unknown key", nil, map[string]any{"repos": []any{map[string]any{"repo": "org/a", "branch": "b", "x": "y"}}}, core.WorkspaceRef{}, `unknown key "x"`},
		{"entry not a string", nil, map[string]any{"repos": []any{map[string]any{"repo": 1}}}, core.WorkspaceRef{}, "must be a string"},
		{"entry empty", nil, map[string]any{"repos": []any{""}}, core.WorkspaceRef{}, "empty repository"},
		{"entry wrong type", nil, map[string]any{"repos": []any{1}}, core.WorkspaceRef{}, "expected a repository name"},
		{"duplicate repository", nil, map[string]any{"repo": "org/a", "branch": "b", "repos": []any{"org/a"}}, core.WorkspaceRef{}, "appears twice"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			jobs := mocks.NewMockJobDispatcher(gomock.NewController(t))
			x := execCtx(t, jobs)
			x.Workflow.Workspace = tt.def
			s := spec("git.push", nil)
			s.Workspace = tt.node
			if tt.wantErr == "" {
				jobs.EXPECT().Run(gomock.Any(), gomock.Any(), gomock.Any()).
					DoAndReturn(func(_ context.Context, _ core.Durable, req core.JobRequest) (core.JobResult, error) {
						require.Equal(t, tt.want, req.Workspace)
						return core.JobResult{Status: core.JobOK}, nil
					})
			}
			_, err := nodes.NewGitPush().Execute(ctx, x, s)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
		})
	}
	jobs := mocks.NewMockJobDispatcher(gomock.NewController(t))
	jobs.EXPECT().Run(gomock.Any(), gomock.Any(), gomock.Any()).Return(core.JobResult{}, errors.New("dispatch failed"))
	_, err := nodes.NewGitPush().Execute(ctx, execCtx(t, jobs), spec("git.push", nil))
	require.ErrorContains(t, err, "dispatch failed")
	_, err = nodes.NewShell().Execute(ctx, execCtx(t, jobs), spec("shell", map[string]any{"run": "validate", "timeout": "x"}))
	require.Error(t, err)
}

func TestAgentExecute(t *testing.T) {
	ctx := context.Background()
	jobs := mocks.NewMockJobDispatcher(gomock.NewController(t))
	var params map[string]any
	jobs.EXPECT().Run(gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _ core.Durable, req core.JobRequest) (core.JobResult, error) {
			require.Equal(t, "agent", req.Kind)
			require.NoError(t, json.Unmarshal(req.Params, &params))
			return core.JobResult{Status: core.JobOK, Port: "approve", Worker: "e1", Output: map[string]any{"verdict": "approve", "summary": "ok", "session_id": "s-9"}}, nil
		})
	s := spec("agent", map[string]any{
		"role": "dev", "verdicts": []any{"approve", "changes"}, "session": "continue(impl)", "agent": "codex",
		"prompt": map[string]any{"file": "prompts/task.md", "with": map[string]any{"task": "{{ ({id: 'T1'}) }}"}},
		"result": map[string]any{"$ref": "schemas/plan.json"},
	})
	out, err := nodes.NewAgent(fixedContract{}, "").Execute(ctx, execCtx(t, jobs), s)
	require.NoError(t, err)
	require.Equal(t, "approve", out.Port)
	declared(t, nodes.Agent{}.Definition(), out.Output)
	require.Equal(t, "e1", out.Output["worker"])
	require.Equal(t, "s-9", out.Output["session_id"])
	require.Equal(t, map[string]any{
		"orc": "", "role": "You are a developer.", "node": `Task: {"id":"T1"} for ABC-1`, "contract": `CONTRACT ["approve","changes"]`,
	}, params["prompt_parts"])
	require.Equal(t, "s-1", params["session_id"])
	require.Equal(t, "e1", params["worker"])
	require.Equal(t, "codex", params["agent"])
	require.Equal(t, "n#2", params["commit_message"])
	require.NotContains(t, params, "model", "absent model adds nothing")
	require.Equal(t, "object", params["result_schema"].(map[string]any)["type"])

	// inline result schema, string prompt, no agent, failed job
	params = nil
	jobs.EXPECT().Run(gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _ core.Durable, req core.JobRequest) (core.JobResult, error) {
			require.NoError(t, json.Unmarshal(req.Params, &params))
			return core.JobResult{Status: core.JobFailed, Error: "no submit_result"}, nil
		})
	s = spec("agent", map[string]any{"prompt": "Do {{input.issue}}", "result": map[string]any{"type": "object"}, "commit": "{{input.issue}}: work", "model": "m-{{input.issue}}",
		"tools": map[string]any{"fake": map[string]any{"issue": "{{input.issue}}"}}})
	out, err = nodes.NewAgent(fixedContract{}, "").Execute(ctx, execCtx(t, jobs), s)
	require.NoError(t, err)
	require.Equal(t, "failed", out.Port)
	require.NotContains(t, params, "agent", "the worker picks its default agent")
	require.Equal(t, "Do ABC-1", params["prompt_parts"].(map[string]any)["node"])
	require.Equal(t, "ABC-1: work", params["commit_message"], "commit is the rendered commit message")
	require.Equal(t, "m-ABC-1", params["model"], "model is rendered")
	require.Equal(t, map[string]any{"fake": map[string]any{"issue": "ABC-1"}}, params["tools"], "tools are rendered")

	errorCases := []struct {
		name     string
		attrs    map[string]any
		contract nodes.ContractRenderer
		want     string
	}{
		{"no session to continue", map[string]any{"prompt": "x", "session": "continue(half)"}, fixedContract{}, "affinity lost"},
		{"unknown continued node", map[string]any{"prompt": "x", "session": "continue(ghost)"}, fixedContract{}, "affinity lost"},
		{"bad session", map[string]any{"prompt": "x", "session": "nope"}, fixedContract{}, "invalid session"},
		{"missing schema", map[string]any{"prompt": "x", "result": map[string]any{"$ref": "schemas/none.json"}}, fixedContract{}, "not found"},
		{"bad schema", map[string]any{"prompt": "x", "result": map[string]any{"$ref": "schemas/bad.json"}}, fixedContract{}, "schemas/bad.json"},
		{"prompt render", map[string]any{"prompt": "{{nope}}"}, fixedContract{}, "render prompt"},
		{"with render", map[string]any{"prompt": map[string]any{"file": "prompts/task.md", "with": map[string]any{"task": "{{nope}}"}}}, fixedContract{}, "prompt.with"},
		{"file render", map[string]any{"prompt": map[string]any{"file": "prompts/task.md"}}, fixedContract{}, "render prompts/task.md"},
		{"contract", map[string]any{"prompt": "x"}, fixedContract{err: errors.New("no template")}, "no template"},
	}
	for _, tt := range errorCases {
		t.Run(tt.name, func(t *testing.T) {
			_, err := nodes.NewAgent(tt.contract, "").Execute(ctx, execCtx(t, nil), spec("agent", tt.attrs))
			require.ErrorContains(t, err, tt.want)
		})
	}
}

func TestAgentContinueVars(t *testing.T) {
	ctx := context.Background()
	run := func(t *testing.T, session string, inline bool) (map[string]any, error) {
		jobs := mocks.NewMockJobDispatcher(gomock.NewController(t))
		var params map[string]any
		jobs.EXPECT().Run(gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes().
			DoAndReturn(func(_ context.Context, _ core.Durable, req core.JobRequest) (core.JobResult, error) {
				require.NoError(t, json.Unmarshal(req.Params, &params))
				return core.JobResult{Status: core.JobOK, Port: "done", Worker: "e7", Output: map[string]any{}}, nil
			})
		x := execCtx(t, jobs)
		x.WorkflowRun.Inline = inline
		_, err := nodes.NewAgent(fixedContract{}, "").Execute(ctx, x, spec("agent", map[string]any{"prompt": "x", "session": session}))
		return params, err
	}
	p, err := run(t, "continue(vars.qa)", false)
	require.NoError(t, err)
	require.Equal(t, "s-7", p["session_id"])
	require.Equal(t, "e7", p["worker"])
	require.NotContains(t, p, "fork")
	p, err = run(t, "continue(vars.qa)", true)
	require.NoError(t, err)
	require.Equal(t, true, p["fork"])
	p, err = run(t, "continue(impl)", true)
	require.NoError(t, err)
	require.Equal(t, true, p["fork"], "an inline child forks every continue")
	_, err = run(t, "continue(vars.part)", false)
	require.ErrorIs(t, err, core.ErrAffinityLost)
	_, err = run(t, "continue(vars.none)", false)
	require.ErrorIs(t, err, core.ErrAffinityLost)
}

func TestJobImage(t *testing.T) {
	ctx := context.Background()
	img := func(v any) map[string]any { return map[string]any{"image": v} }
	tests := []struct {
		name    string
		wfImage map[string]any
		node    map[string]any
		run     core.RunInput
		want    string
		wantErr string
	}{
		{"none is default", nil, nil, core.RunInput{WorkflowRunID: "i"}, "default", ""},
		{"inherited", nil, nil, core.RunInput{WorkflowRunID: "i", Image: "big"}, "big", ""},
		{"workflow over inherited", img("{{input.issue.toLowerCase()}}x"), nil, core.RunInput{WorkflowRunID: "i", Image: "big"}, "abc-1x", ""},
		{"node over workflow", img("wf"), img("node"), core.RunInput{WorkflowRunID: "i"}, "node", ""},
		{"shared keeps", nil, nil, core.RunInput{WorkflowRunID: "c", SandboxRunID: "i", Image: "big"}, "", ""},
		{"shared explicit", nil, img("gpu"), core.RunInput{WorkflowRunID: "c", SandboxRunID: "i"}, "gpu", ""},
		{"empty render", img("{{''}}"), nil, core.RunInput{WorkflowRunID: "i"}, "", "sandbox.image rendered empty"},
		{"bad name", img("Big Image"), nil, core.RunInput{WorkflowRunID: "i"}, "", "sandbox.image"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got string
			jobs := mocks.NewMockJobDispatcher(gomock.NewController(t))
			jobs.EXPECT().Run(gomock.Any(), gomock.Any(), gomock.Any()).
				DoAndReturn(func(_ context.Context, _ core.Durable, req core.JobRequest) (core.JobResult, error) {
					got = req.Image
					return core.JobResult{Status: core.JobOK}, nil
				}).AnyTimes()
			x := execCtx(t, jobs)
			x.WorkflowRun = tt.run
			x.Workflow.Sandbox = tt.wfImage
			s := spec("shell", map[string]any{"cmd": "make"})
			s.Sandbox = tt.node
			_, err := nodes.NewShell().Execute(ctx, x, s)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestJobEgress(t *testing.T) {
	ctx := context.Background()
	eg := func(m map[string]any) map[string]any { return map[string]any{"access": m} }
	tests := []struct {
		name   string
		wf     map[string]any
		node   map[string]any
		kind   string
		want   any
		absent bool
	}{
		{"absent", nil, nil, "shell", nil, true},
		{"workflow only rendered", eg(map[string]any{"github": map[string]any{"read": []any{"{{input.issue}}"}}}), nil, "shell",
			map[string]any{"github": map[string]any{"read": []any{"ABC-1"}}}, false},
		{"node wins per name", eg(map[string]any{"github": map[string]any{"read": []any{"a/b"}}, "openai": map[string]any{}}),
			eg(map[string]any{"github": map[string]any{"read": []any{"c/d"}}}), "agent",
			map[string]any{"github": map[string]any{"read": []any{"c/d"}}, "openai": map[string]any{}}, false},
		{"other kinds carry none", eg(map[string]any{"github": map[string]any{}}), nil, "git.push", nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var params map[string]any
			jobs := mocks.NewMockJobDispatcher(gomock.NewController(t))
			jobs.EXPECT().Run(gomock.Any(), gomock.Any(), gomock.Any()).
				DoAndReturn(func(_ context.Context, _ core.Durable, req core.JobRequest) (core.JobResult, error) {
					require.NoError(t, json.Unmarshal(req.Params, &params))
					return core.JobResult{Status: core.JobOK}, nil
				}).AnyTimes()
			x := execCtx(t, jobs)
			x.Workflow.Sandbox = tt.wf
			var err error
			switch tt.kind {
			case "shell":
				s := spec("shell", map[string]any{"cmd": "make"})
				s.Sandbox = tt.node
				_, err = nodes.NewShell().Execute(ctx, x, s)
			case "agent":
				s := spec("agent", map[string]any{"prompt": "x"})
				s.Sandbox = tt.node
				_, err = nodes.NewAgent(fixedContract{}, "").Execute(ctx, x, s)
			default:
				s := spec("git.push", map[string]any{})
				s.Sandbox = tt.node
				_, err = nodes.NewGitPush().Execute(ctx, x, s)
			}
			require.NoError(t, err)
			if tt.absent {
				require.NotContains(t, params, "access")
				return
			}
			require.Equal(t, tt.want, params["access"])
		})
	}
}

func TestJobCaches(t *testing.T) {
	ctx := context.Background()
	c := func(m map[string]any) map[string]any { return map[string]any{"caches": m} }
	tests := []struct {
		name    string
		wf      map[string]any
		node    map[string]any
		kind    string
		want    map[string]string
		wantErr string
	}{
		{"absent", nil, nil, "shell", nil, ""},
		{"workflow rendered", c(map[string]any{"cargo": "{{input.issue}}/reg"}), nil, "shell", map[string]string{"cargo": "ABC-1/reg"}, ""},
		{"whole template", map[string]any{"caches": "{{ {'cargo': '~/.cargo'} }}"}, nil, "agent", map[string]string{"cargo": "~/.cargo"}, ""},
		{"node wins per name", c(map[string]any{"a": "/x", "b": "/y"}), c(map[string]any{"b": "/z", "c": "/w"}), "agent",
			map[string]string{"a": "/x", "b": "/z", "c": "/w"}, ""},
		{"other kinds carry none", c(map[string]any{"a": "/x"}), nil, "git.push", nil, ""},
		{"bad name", c(map[string]any{"Bad": "/x"}), nil, "shell", nil, `cache "Bad" is not a cache name`},
		{"empty rendered path", c(map[string]any{"a": "{{''}}"}), nil, "shell", nil, `cache "a": path is empty`},
		{"git", nil, c(map[string]any{"a": "x/.git"}), "shell", nil, `cache "a": path "x/.git" has a .git component`},
		{"overlap after merge", c(map[string]any{"a": "/x"}), c(map[string]any{"b": "/x/y"}), "shell", nil, `caches "a" and "b" overlap`},
		{"not a path", c(map[string]any{"a": 3}), nil, "shell", nil, `cache "a" path must be a string`},
		{"not a mapping", map[string]any{"caches": "{{input.issue}}"}, nil, "shell", nil, "must render to a mapping"},
		{"too many", c(map[string]any{"a": "/a", "b": "/b", "c": "/c", "d": "/d", "e": "/e"}), c(map[string]any{"f": "/f", "g": "/g", "h": "/h", "i": "/i"}), "shell", nil, "the limit is 8"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got core.JobRequest
			jobs := mocks.NewMockJobDispatcher(gomock.NewController(t))
			jobs.EXPECT().Run(gomock.Any(), gomock.Any(), gomock.Any()).
				DoAndReturn(func(_ context.Context, _ core.Durable, req core.JobRequest) (core.JobResult, error) {
					got = req
					return core.JobResult{Status: core.JobOK}, nil
				}).AnyTimes()
			x := execCtx(t, jobs)
			x.Workflow.Sandbox = tt.wf
			var err error
			switch tt.kind {
			case "shell":
				s := spec("shell", map[string]any{"cmd": "make"})
				s.Sandbox = tt.node
				_, err = nodes.NewShell().Execute(ctx, x, s)
			case "agent":
				s := spec("agent", map[string]any{"prompt": "x"})
				s.Sandbox = tt.node
				_, err = nodes.NewAgent(fixedContract{}, "").Execute(ctx, x, s)
			default:
				s := spec("git.push", map[string]any{})
				s.Sandbox = tt.node
				_, err = nodes.NewGitPush().Execute(ctx, x, s)
			}
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, got.Caches)
		})
	}
}

func TestAgentSkills(t *testing.T) {
	s := spec("agent", map[string]any{"prompt": "x", "skills": []any{"b", "a", "c"}})
	require.Empty(t, nodes.NewAgent(fixedContract{}, "").Validate(s, vc(t)))
	bad := spec("agent", map[string]any{"prompt": "x", "skills": []any{"Bad Name"}})
	require.NotEmpty(t, nodes.NewAgent(fixedContract{}, "").Validate(bad, vc(t)))

	jobs := mocks.NewMockJobDispatcher(gomock.NewController(t))
	var got []string
	jobs.EXPECT().Run(gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _ core.Durable, req core.JobRequest) (core.JobResult, error) {
			got = req.Skills
			return core.JobResult{Status: core.JobOK, Port: "done"}, nil
		})
	x := execCtx(t, jobs)
	x.Workflow.Skills = []string{"c", "z"}
	_, err := nodes.NewAgent(fixedContract{}, "").Execute(context.Background(), x, s)
	require.NoError(t, err)
	require.Equal(t, []string{"a", "b", "c", "z"}, got)
}

func TestJobPool(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name string
		typ  core.NodeType
		spec core.NodeSpec
		want string
	}{
		{"shell default", nodes.NewShell(), spec("shell", map[string]any{"cmd": "make"}), "heavy"},
		{"shell key", nodes.NewShell(), spec("shell", map[string]any{"cmd": "make", "concurrency_pool": "gpu"}), "gpu"},
		{"sync", nodes.NewGitSyncBase(), spec("git.sync-base", nil), "light"},
		{"rebase", nodes.NewGitRebase(), spec("git.rebase", map[string]any{"onto": "f", "message": "m"}), "light"},
		{"push", nodes.NewGitPush(), spec("git.push", nil), "light"},
		{"tag", nodes.NewGitTag(), spec("git.tag", map[string]any{"name": "v1"}), "light"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got string
			jobs := mocks.NewMockJobDispatcher(gomock.NewController(t))
			jobs.EXPECT().Run(gomock.Any(), gomock.Any(), gomock.Any()).
				DoAndReturn(func(_ context.Context, _ core.Durable, req core.JobRequest) (core.JobResult, error) {
					got = req.ConcurrencyPool
					return core.JobResult{Status: core.JobOK}, nil
				})
			_, err := tt.typ.Execute(ctx, execCtx(t, jobs), tt.spec)
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestPoolValidation(t *testing.T) {
	vc := vc(t)
	probs := nodes.NewShell().Validate(spec("shell", map[string]any{"cmd": "x", "concurrency_pool": "Bad Pool"}), vc)
	require.Len(t, probs, 1)
	require.Contains(t, probs[0].Message, "concurrency_pool")
	require.NotEmpty(t, nodes.NewShell().Validate(spec("shell", map[string]any{"cmd": "x", "concurrency_pool": 3}), vc))
	require.Empty(t, nodes.NewShell().Validate(spec("shell", map[string]any{"cmd": "x", "concurrency_pool": "gpu"}), vc))
	require.NotEmpty(t, nodes.NewGitPush().Validate(spec("git.push", map[string]any{"concurrency_pool": "gpu"}), vc))
}
