package plugin

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"orc/internal/core"
	"orc/internal/cp"
	"orc/internal/nodes"
	"orc/internal/secret"
)

type fakePlugin struct {
	name string
	c    Contribution
}

func (f fakePlugin) Name() string                                    { return f.name }
func (f fakePlugin) Build(PluginDeps, Decoder) (Contribution, error) { return f.c, nil }
func (f fakePlugin) Check(Decoder, *secret.Checker) error            { return nil }
func (f fakePlugin) Offline(Decoder) Contribution {
	return Contribution{NodeTypes: f.c.NodeTypes, EventTypes: f.c.EventTypes, UI: f.c.UI, HasSecretStore: f.c.SecretStore != nil}
}

type fakeSource struct{ ref core.EntityRef }

func (s fakeSource) Changed(context.Context, core.PollCursor) ([]core.EntityRef, core.PollCursor, error) {
	return []core.EntityRef{s.ref}, core.PollCursor{}, nil
}
func (s fakeSource) Webhook(context.Context, map[string][]string, []byte) ([]core.EntityRef, error) {
	return []core.EntityRef{s.ref}, nil
}
func (s fakeSource) Subscribed([]core.Subscription) []core.EntityRef { return nil }

func (s fakeSource) Fetch(context.Context, core.EntityRef) (core.EntitySnapshot, error) {
	return core.EntitySnapshot{Ref: s.ref}, nil
}

type fakeDiffer struct{ subject string }

func (d fakeDiffer) Diff(*core.EntitySnapshot, core.EntitySnapshot) ([]core.Event, error) {
	return []core.Event{{Type: "acme.changed", Subject: d.subject}}, nil
}

type nodeStub struct{ core.NodeType }

func goodUI() core.UIEntry {
	return core.UIEntry{System: "acme", Kind: "issue", Label: "Acme", Icon: []string{"M0 0L1 1"}}
}

func TestAddRejectsDuplicateAndCoreNames(t *testing.T) {
	r := NewRegistry()
	if err := r.Add(fakePlugin{name: "acme"}); err != nil {
		t.Fatal(err)
	}
	if err := r.Add(fakePlugin{name: "acme"}); !errors.Is(err, core.ErrAlreadyExists) {
		t.Errorf("duplicate: %v", err)
	}
	for _, n := range []string{"chat", "git", "repos", ""} {
		if err := r.Add(fakePlugin{name: n}); err == nil {
			t.Errorf("name %q accepted", n)
		}
	}
	if got := r.Names(); len(got) != 1 || got[0] != "acme" {
		t.Errorf("names: %v", got)
	}
}

func TestCheckRejectsForeignContributions(t *testing.T) {
	cases := map[string]Contribution{
		"node type":                  {NodeTypes: map[string]core.NodeType{"other.do": nodeStub{}}},
		"script func":                {ScriptFunctions: map[string]cp.ScriptFunc{"other.x": func(context.Context, []any) (any, error) { return nil, nil }}},
		"script func without prefix": {ScriptFunctions: map[string]cp.ScriptFunc{"acme": func(context.Context, []any) (any, error) { return nil, nil }}},
		"ui system":                  {UI: []core.UIEntry{{System: "other", Label: "O", Icon: []string{"M0 0"}}}},
		"ui icon":                    {UI: []core.UIEntry{{System: "acme", Label: "O", Icon: []string{"<svg>"}}}},
		"source only":                {Source: fakeSource{}},
		"proxy":                      {Proxies: map[string]cp.Proxy{"other": nil}},
		"proxy prefix without slash": {Proxies: map[string]cp.Proxy{"acmex": nil}},
		"proxy name offline":         {ProxyNames: []string{"other/x"}},
		"event type":                 {EventTypes: []string{"other.changed"}},
		"event type without prefix":  {EventTypes: []string{"changed"}},
	}
	for name, c := range cases {
		if _, err := Check("acme", c); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	ok := Contribution{
		NodeTypes:       map[string]core.NodeType{"acme.do": nodeStub{}},
		ScriptFunctions: map[string]cp.ScriptFunc{"acme.token": func(context.Context, []any) (any, error) { return nil, nil }},
		Proxies:         map[string]cp.Proxy{"acme": nil, "acme/docs": nil},
		ProxyNames:      []string{"acme", "acme/docs"},
		UI:              []core.UIEntry{goodUI()},
	}
	if _, err := Check("acme", ok); err != nil {
		t.Errorf("valid: %v", err)
	}
}

func TestCheckSkills(t *testing.T) {
	good := core.Skill{Files: map[string]string{"SKILL.md": "---\nname: acme\ndescription: d\n---\nbody\n"}}
	if _, err := Check("acme", Contribution{Skills: map[string]core.Skill{"acme": good}}); err != nil {
		t.Errorf("valid: %v", err)
	}
	dash := core.Skill{Files: map[string]string{"SKILL.md": "---\nname: acme-docs\ndescription: d\n---\n"}}
	if _, err := Check("acme", Contribution{Skills: map[string]core.Skill{"acme-docs": dash}}); err != nil {
		t.Errorf("valid prefixed: %v", err)
	}
	foreign := core.Skill{Files: map[string]string{"SKILL.md": "---\nname: other\ndescription: d\n---\n"}}
	bad := map[string]map[string]core.Skill{
		"foreign prefix": {"other": foreign},
		"prefix no dash": {"acmex": good},
		"malformed":      {"acme": {Files: map[string]string{"README.md": "x"}}},
		"missing descr":  {"acme": {Files: map[string]string{"SKILL.md": "---\nname: acme\n---\n"}}},
	}
	for n, sk := range bad {
		if _, err := Check("acme", Contribution{Skills: sk}); err == nil {
			t.Errorf("%s: accepted", n)
		}
	}
}

func TestSourceWrapper(t *testing.T) {
	c, err := Check("acme", Contribution{Source: fakeSource{ref: core.EntityRef{Source: "other"}}, Differ: fakeDiffer{subject: "acme:1"}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, _, err := c.Source.Changed(ctx, core.PollCursor{}); err == nil {
		t.Error("Changed: foreign source accepted")
	}
	if _, err := c.Source.Webhook(ctx, nil, nil); err == nil {
		t.Error("Webhook: foreign source accepted")
	}
	if _, err := c.Source.Fetch(ctx, core.EntityRef{}); err == nil {
		t.Error("Fetch: foreign source accepted")
	}
	c, _ = Check("acme", Contribution{Source: fakeSource{ref: core.EntityRef{Source: "acme"}}, Differ: fakeDiffer{subject: "acme:1"}})
	if _, _, err := c.Source.Changed(ctx, core.PollCursor{}); err != nil {
		t.Error(err)
	}
}

type challengeSource struct{ fakeSource }

func (challengeSource) Challenge(_ map[string][]string, body []byte) ([]byte, bool, error) {
	return body, true, nil
}

type challenger interface {
	Challenge(map[string][]string, []byte) ([]byte, bool, error)
}

func TestSourceWrapperPassesChallenge(t *testing.T) {
	c, err := Check("acme", Contribution{Source: challengeSource{}, Differ: fakeDiffer{subject: "acme:1"}})
	if err != nil {
		t.Fatal(err)
	}
	ch, ok := c.Source.(challenger)
	if !ok {
		t.Fatal("wrapped source hides Challenge")
	}
	ans, isChallenge, err := ch.Challenge(nil, []byte("abc"))
	if err != nil || !isChallenge || string(ans) != "abc" {
		t.Errorf("Challenge = %q, %v, %v", ans, isChallenge, err)
	}
	c, _ = Check("acme", Contribution{Source: fakeSource{}, Differ: fakeDiffer{subject: "acme:1"}})
	if _, isChallenge, err := c.Source.(challenger).Challenge(nil, []byte("abc")); isChallenge || err != nil {
		t.Errorf("source without challenges: %v, %v", isChallenge, err)
	}
}

func TestDifferWrapper(t *testing.T) {
	c, _ := Check("acme", Contribution{Source: fakeSource{}, Differ: fakeDiffer{subject: "github:1"}, EventTypes: []string{"acme.changed"}})
	_, err := c.Differ.Diff(nil, core.EntitySnapshot{})
	if err == nil || !strings.Contains(err.Error(), "github:1") {
		t.Errorf("foreign subject: %v", err)
	}
	c, _ = Check("acme", Contribution{Source: fakeSource{}, Differ: fakeDiffer{subject: "acme:1"}})
	if _, err := c.Differ.Diff(nil, core.EntitySnapshot{}); err == nil || !strings.Contains(err.Error(), "acme.changed") {
		t.Errorf("undeclared event type: %v", err)
	}
	c, _ = Check("acme", Contribution{Source: fakeSource{}, Differ: fakeDiffer{subject: "acme:1"}, EventTypes: []string{"acme.changed"}})
	if _, err := c.Differ.Diff(nil, core.EntitySnapshot{}); err != nil {
		t.Error(err)
	}
}

func TestTestPluginOnFake(t *testing.T) {
	p := fakePlugin{name: "acme", c: Contribution{
		Source: fakeSource{ref: core.EntityRef{Source: "acme"}}, Differ: fakeDiffer{subject: "acme:1"}, EventTypes: []string{"acme.changed"},
		NodeTypes: map[string]core.NodeType{"acme.do": nodeStub{}}, UI: []core.UIEntry{goodUI()},
	}}
	TestPlugin(t, p, p.c)
}

type fakeStore struct{}

func (fakeStore) Get(context.Context, string) (string, error) { return "v", nil }

func TestSecretStoreContribution(t *testing.T) {
	p := fakePlugin{name: "acme", c: Contribution{SecretStore: fakeStore{}}}
	TestPlugin(t, p, p.c)
	if !p.Offline(nil).HasSecretStore {
		t.Error("Offline must set HasSecretStore")
	}
	if _, err := Check("acme", p.c); err != nil {
		t.Error(err)
	}
	if _, err := Check("env", Contribution{SecretStore: fakeStore{}}); err == nil {
		t.Error("a store on a plugin named env must be rejected")
	}
	if err := NewRegistry().Add(fakePlugin{name: "env"}); err == nil {
		t.Error("env must be a reserved plugin name")
	}
}

type foreignDescriber struct{}

func (foreignDescriber) DescribeEvent(core.EventFilter) (core.EventDescription, bool) {
	return core.EventDescription{What: "a thing", Link: &core.Link{System: "other"}}, true
}

func TestCheckDropsForeignDescription(t *testing.T) {
	c, err := Check("mine", Contribution{Describers: []core.EventDescriber{foreignDescriber{}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Describers[0].DescribeEvent(core.EventFilter{Type: "mine.x"}); ok {
		t.Error("a description linking to another system must be dropped")
	}
}

type sandboxFake struct {
	fakePlugin
	proxies []SandboxProxy
	git     string
}

func (s sandboxFake) SandboxProxies(Decoder) ([]SandboxProxy, error) { return s.proxies, nil }
func (s sandboxFake) GitProxy() string                               { return s.git }
func (s sandboxFake) GitFiles(PluginDeps, Decoder) (nodes.RepoFiles, error) {
	return nil, nil
}

func TestCheckProxyName(t *testing.T) {
	for _, n := range []string{"acme", "acme/x"} {
		if err := checkProxyName("acme", n); err != nil {
			t.Errorf("%q: %v", n, err)
		}
	}
	for _, n := range []string{"acmex", "acme-x", "other", ""} {
		if err := checkProxyName("acme", n); err == nil {
			t.Errorf("%q accepted", n)
		}
	}
}

func TestCheckProxyNameReserved(t *testing.T) {
	for _, n := range []string{"entrance", "orc"} {
		if err := checkProxyName(n, n); err == nil {
			t.Errorf("%q accepted", n)
		}
	}
}

func TestCheckHost(t *testing.T) {
	for _, h := range []string{"github.com", "api.github.com", "registry-1.docker.io", "a"} {
		if err := CheckHost(h); err != nil {
			t.Errorf("%q: %v", h, err)
		}
	}
	for _, h := range []string{"", "github.com:443", "https://github.com", "github.com/x", "*.github.com", "a..b", "-a.com", "GitHub.com", "a.com."} {
		if err := CheckHost(h); err == nil {
			t.Errorf("%q accepted", h)
		}
	}
}

func TestSandboxProxyHostsChecked(t *testing.T) {
	ok := sandboxFake{fakePlugin: fakePlugin{name: "acme"}, proxies: []SandboxProxy{{Name: "acme", Hosts: []string{"a.example.com"}, Daemon: true}}, git: "acme"}
	if probs := sandboxProblems(ok, nil); len(probs) != 0 {
		t.Fatal(probs)
	}
	bad := sandboxFake{fakePlugin: fakePlugin{name: "acme"}, proxies: []SandboxProxy{{Name: "acme", Hosts: []string{"a.example.com:443"}}}, git: "acme"}
	probs := sandboxProblems(bad, nil)
	if len(probs) != 1 || !strings.Contains(probs[0].Error(), `"acme"`) {
		t.Fatalf("problems: %v", probs)
	}
}

func TestSandboxProxyNamesAndGitProxy(t *testing.T) {
	good := sandboxFake{fakePlugin: fakePlugin{name: "acme"}, proxies: []SandboxProxy{{Name: "acme"}}, git: "acme"}
	TestPlugin(t, good)
	for name, p := range map[string]sandboxFake{
		"foreign name": {fakePlugin: fakePlugin{name: "acme"}, proxies: []SandboxProxy{{Name: "other"}}},
		"no git proxy": {fakePlugin: fakePlugin{name: "acme"}, proxies: []SandboxProxy{{Name: "acme/x"}}, git: "acme"},
	} {
		if len(sandboxProblems(p, nil)) == 0 {
			t.Errorf("%s: no problem reported", name)
		}
	}
}

func TestCheckProxyClashes(t *testing.T) {
	if err := CheckProxyClashes(map[string][]string{"a": {"a"}, "b": {"b", "b/x"}}, []string{"corp"}); err != nil {
		t.Error(err)
	}
	if err := CheckProxyClashes(map[string][]string{"a": {"a", "a"}}, nil); err == nil {
		t.Error("duplicate within plugin not reported")
	}
	if err := CheckProxyClashes(map[string][]string{"a": {"a"}}, []string{"a"}); err == nil {
		t.Error("clash with hand-written not reported")
	}
}

func TestCheckListen(t *testing.T) {
	if c, err := Check("acme", Contribution{}); err != nil || c.Listen != nil {
		t.Fatalf("nil Listen: %v", err)
	}
	var got []core.EntityRef
	c, err := Check("acme", Contribution{Listen: func(_ context.Context, enqueue func(core.EntityRef)) error {
		enqueue(core.EntityRef{Source: "acme", ID: "1"})
		enqueue(core.EntityRef{Source: "other", ID: "2"})
		return nil
	}})
	if err != nil || c.Listen == nil {
		t.Fatalf("set Listen: %v", err)
	}
	if err := c.Listen(context.Background(), func(r core.EntityRef) { got = append(got, r) }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Source != "acme" {
		t.Fatalf("got %v, want only the acme reference", got)
	}
}

type fakeHook struct{ evs []core.Event }

func (h fakeHook) ServeHook(http.ResponseWriter, *http.Request, string) core.HookResult {
	return core.HookResult{Events: h.evs}
}

func TestCheckWrapsHook(t *testing.T) {
	for _, tc := range []struct {
		name string
		ev   core.Event
		ok   bool
	}{
		{"fine", core.Event{Type: "acme.got", Subject: "acme:x"}, true},
		{"undeclared type", core.Event{Type: "acme.other", Subject: "acme:x"}, false},
		{"foreign subject", core.Event{Type: "acme.got", Subject: "jira:x"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := Check("acme", Contribution{EventTypes: []string{"acme.got"}, Hook: fakeHook{evs: []core.Event{tc.ev}}})
			if err != nil {
				t.Fatal(err)
			}
			res := c.Hook.ServeHook(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/hooks/acme", nil), "")
			if tc.ok && (res.Status != 0 || len(res.Events) != 1) {
				t.Errorf("rejected: %+v", res)
			}
			if !tc.ok && (res.Status != http.StatusInternalServerError || len(res.Events) != 0) {
				t.Errorf("accepted: %+v", res)
			}
		})
	}
}

type oneEventHook struct{ ev core.Event }

func (h oneEventHook) ServeHook(http.ResponseWriter, *http.Request, string) core.HookResult {
	return core.HookResult{Events: []core.Event{h.ev}}
}

func clientPlugin(c Contribution) fakePlugin {
	c.ScriptClients = map[string]cp.Proxy{"acme": nil}
	c.HookSecret = "env:ACME_HOOK"
	return fakePlugin{name: "acme", c: c}
}

func buildWith(t *testing.T, p fakePlugin, exts ...Extension) (Contribution, error) {
	t.Helper()
	r := NewRegistry()
	if err := r.Add(p); err != nil {
		t.Fatal(err)
	}
	return r.Build("acme", PluginDeps{}, nil, func(string, PluginDeps, Contribution) ([]Extension, error) { return exts, nil })
}

func TestBuildMergesExtensions(t *testing.T) {
	p := clientPlugin(Contribution{
		NodeTypes:  map[string]core.NodeType{"acme.base": nodeStub{}},
		EventTypes: []string{"acme.base"},
	})
	c, err := buildWith(t, p,
		Extension{Key: "one", Source: fakeSource{ref: core.EntityRef{Source: "acme.one"}}, Differ: fakeDiffer{subject: "acme:1"},
			PollInterval: 5, NodeTypes: map[string]core.NodeType{"acme.list": nodeStub{}}, EventTypes: []string{"acme.changed"}},
		Extension{Key: "two", Hook: oneEventHook{ev: core.Event{Type: "acme.changed", Subject: "acme:2"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := c.NodeTypes["acme.list"]; !ok || len(c.NodeTypes) != 2 {
		t.Errorf("node types: %v", c.NodeTypes)
	}
	if len(c.EventTypes) != 2 || len(c.Extensions) != 2 {
		t.Errorf("event types %v, extensions %d", c.EventTypes, len(c.Extensions))
	}
	if _, err := c.Extensions[0].Source.Fetch(context.Background(), core.EntityRef{}); err != nil {
		t.Errorf("extension source of its own name refused: %v", err)
	}
	if _, err := c.Extensions[0].Differ.Diff(nil, core.EntitySnapshot{}); err != nil {
		t.Errorf("differ: %v", err)
	}
	if res := c.Extensions[1].Hook.ServeHook(nil, nil, ""); res.Status != 0 {
		t.Errorf("hook: %v", res)
	}
}

func TestExtensionWrappersEnforceNames(t *testing.T) {
	p := clientPlugin(Contribution{})
	c, err := buildWith(t, p,
		Extension{Key: "one", Source: fakeSource{ref: core.EntityRef{Source: "acme"}}, Differ: fakeDiffer{subject: "other:1"}, EventTypes: []string{"acme.changed"}},
		Extension{Key: "two", Hook: oneEventHook{ev: core.Event{Type: "acme.changed", Subject: "other:1"}}, EventTypes: []string{"acme.two"}})
	if err != nil {
		t.Fatal(err)
	}
	// the source name of the extension is acme.one, not acme
	if _, err := c.Extensions[0].Source.Fetch(context.Background(), core.EntityRef{}); err == nil {
		t.Error("source of the plugin's name accepted")
	}
	if _, err := c.Extensions[0].Differ.Diff(nil, core.EntitySnapshot{}); err == nil {
		t.Error("foreign subject accepted")
	}
	if res := c.Extensions[1].Hook.ServeHook(nil, nil, ""); res.Status != http.StatusInternalServerError {
		t.Errorf("hook: %v", res)
	}
}

func TestBuildExtensionClashes(t *testing.T) {
	base := Contribution{NodeTypes: map[string]core.NodeType{"acme.base": nodeStub{}}, EventTypes: []string{"acme.base"}}
	nt := func(n string) map[string]core.NodeType { return map[string]core.NodeType{n: nodeStub{}} }
	cases := map[string][]Extension{
		"node with plugin":      {{Key: "a", NodeTypes: nt("acme.base")}},
		"node between two":      {{Key: "a", NodeTypes: nt("acme.x")}, {Key: "b", NodeTypes: nt("acme.x")}},
		"event with plugin":     {{Key: "a", EventTypes: []string{"acme.base"}}},
		"event between two":     {{Key: "a", EventTypes: []string{"acme.x"}}, {Key: "b", EventTypes: []string{"acme.x"}}},
		"foreign node type":     {{Key: "a", NodeTypes: nt("other.x")}},
		"same key twice":        {{Key: "a"}, {Key: "a"}},
		"source without differ": {{Key: "a", Source: fakeSource{}}},
	}
	for name, exts := range cases {
		if _, err := buildWith(t, clientPlugin(base), exts...); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	_, err := buildWith(t, clientPlugin(base), Extension{Key: "a", NodeTypes: nt("acme.x")}, Extension{Key: "b", NodeTypes: nt("acme.x")})
	if err == nil || !strings.Contains(err.Error(), `"a"`) || !strings.Contains(err.Error(), `"b"`) {
		t.Errorf("clash must name both: %v", err)
	}
}

func TestBuildExtensionsNeedScriptClient(t *testing.T) {
	r := NewRegistry()
	_ = r.Add(fakePlugin{name: "acme"})
	_, err := r.Build("acme", PluginDeps{}, nil, func(string, PluginDeps, Contribution) ([]Extension, error) { return nil, nil })
	if err == nil || !strings.Contains(err.Error(), `"acme"`) {
		t.Errorf("err: %v", err)
	}
	if _, err := r.Build("acme", PluginDeps{}, nil, nil); err != nil {
		t.Errorf("without scripts: %v", err)
	}
}

func TestCheckScriptClients(t *testing.T) {
	for name, c := range map[string]Contribution{
		"client name":                 {ScriptClients: map[string]cp.Proxy{"other": nil}},
		"client prefix without dash":  {ScriptClients: map[string]cp.Proxy{"acmex": nil}},
		"hook secret without clients": {HookSecret: "env:X"},
	} {
		if _, err := Check("acme", c); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := Check("acme", Contribution{ScriptClients: map[string]cp.Proxy{"acme": nil, "acme-x": nil}, HookSecret: "env:X"}); err != nil {
		t.Errorf("valid: %v", err)
	}
}

func TestCheckHostClashes(t *testing.T) {
	if err := CheckHostClashes([]SandboxProxy{{Name: "a", Hosts: []string{"a.example"}}, {Name: "b", Hosts: []string{"b.example", "c.example"}}}); err != nil {
		t.Fatal(err)
	}
	err := CheckHostClashes([]SandboxProxy{{Name: "a", Hosts: []string{"a.example"}}, {Name: "corp", Hosts: []string{"x.example", "a.example"}}})
	if err == nil || !strings.Contains(err.Error(), `"a" and by proxy "corp"`) || !strings.Contains(err.Error(), "a.example") {
		t.Fatalf("both owners are named: %v", err)
	}
	if err := CheckHostClashes([]SandboxProxy{{Name: "a", Hosts: []string{"a.example", "a.example"}}}); err == nil {
		t.Fatal("a host twice in one proxy is a clash")
	}
}
