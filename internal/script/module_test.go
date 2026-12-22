package script

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dop251/goja"
)

const modSrc = `
const hidden = 1;
export const answer = 42;
export let list = [1, 2];
export function add(a, b) { return a + b + hidden; }
export async function later(x) { await null; return x * 2; }
export async function fail() { await null; throw new Error("nope"); }
export function boom() { throw new Error("bang"); }
export function spin() { while (true) {} }
export function rnd() { return Math.random(); }
export function now() { return new Date(); }
export function counter() { return (globalThis.n = (globalThis.n || 0) + 1); }
const s = "export const fake = 1"; // export const nope
/* export default 1 */
const t = ` + "`export ${1 + 1} import x`" + `;
`

func call(m *Module, name string, args ...any) (any, error) {
	return m.Call(context.Background(), time.Second, name, nil, args...)
}

func TestModuleExports(t *testing.T) {
	m, err := LoadModule("m.js", modSrc)
	if err != nil {
		t.Fatal(err)
	}
	if !m.Has("answer") || m.Has("hidden") || m.Has("fake") {
		t.Fatal("wrong exports")
	}
	if m.Value("answer") != int64(42) {
		t.Fatalf("answer %#v", m.Value("answer"))
	}
	if got, err := call(m, "add", 1, 2); err != nil || got != int64(4) {
		t.Fatalf("add %v %v", got, err)
	}
}

func TestModuleRejected(t *testing.T) {
	for src, want := range map[string]string{
		"const a = 1;\nexport default 1;": "line 2",
		"export { a };":                   "line 1",
		"export * from 'x';":              "line 1",
		"\n\nimport x from 'x';":          "line 3",
		"export const {a} = {a: 1};":      "line 1",
		"export class A {}":               "line 1",
		"export function* g() {}":         "line 1",
		"const x = () => import('y');":    "",
	} {
		_, err := LoadModule("m.js", src)
		if want == "" {
			continue // not top level: a runtime matter
		}
		if !errors.Is(err, ErrModule) || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", src, err)
		}
	}
}

func TestModuleAsync(t *testing.T) {
	m, _ := LoadModule("m.js", modSrc)
	if got, err := call(m, "later", 4); err != nil || got != int64(8) {
		t.Fatalf("%v %v", got, err)
	}
	_, err := call(m, "fail")
	if !errors.Is(err, ErrThrown) || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("%v", err)
	}
	if _, err := call(m, "boom"); !errors.Is(err, ErrThrown) {
		t.Fatalf("%v", err)
	}
}

func TestModuleDenyAndTimeout(t *testing.T) {
	m, _ := LoadModule("m.js", modSrc)
	for _, n := range []string{"rnd", "now"} {
		if _, err := call(m, n); !errors.Is(err, ErrThrown) {
			t.Errorf("%s: %v", n, err)
		}
	}
	_, err := m.Call(context.Background(), 50*time.Millisecond, "spin", nil)
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("%v", err)
	}
	if got, err := call(m, "add", 1, 1); err != nil || got != int64(3) {
		t.Fatalf("after timeout %v %v", got, err)
	}
}

func TestModuleHelperNotCounted(t *testing.T) {
	m, _ := LoadModule("m.js", `export function f() { return slow(); }`)
	var rt *goja.Runtime
	bind := func(r *goja.Runtime) error {
		rt = r
		return r.Set("slow", m.Helper(func() *goja.Runtime { return rt }, func(goja.FunctionCall) goja.Value {
			time.Sleep(150 * time.Millisecond)
			return rt.ToValue("ok")
		}))
	}
	got, err := m.Call(context.Background(), 50*time.Millisecond, "f", bind)
	if err != nil || got != "ok" {
		t.Fatalf("%v %v", got, err)
	}
}

func TestModuleConcurrent(t *testing.T) {
	m, _ := LoadModule("m.js", modSrc)
	var wg sync.WaitGroup
	var sum atomic.Int64
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := call(m, "counter"); err != nil {
				t.Error(err)
			}
			sum.Add(1)
		}()
	}
	wg.Wait()
	if got := sum.Load(); got != 20 {
		t.Fatalf("got %v", got)
	}
}

func TestModuleCallsDoNotWaitForEachOther(t *testing.T) {
	m, err := LoadModule("m.js", `export function f() { return block(); }
export function g() { return 7; }`)
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		var rt *goja.Runtime
		_, err := m.Call(context.Background(), time.Second, "f", func(r *goja.Runtime) error {
			rt = r
			return r.Set("block", m.Helper(func() *goja.Runtime { return rt }, func(goja.FunctionCall) goja.Value {
				close(started)
				<-release
				return goja.Undefined()
			}))
		})
		done <- err
	}()
	<-started
	got, err := call(m, "g")
	if err != nil || got != int64(7) {
		t.Fatalf("%v %v", got, err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

const roSrc = `
export function write(x) { x.a = 1; }
export function del(x) { delete x.a; }
export function nested(x) { x.o.list.push(3); }
export function deep(x) { x.o.k = 1; }
export function reads(x) {
	return { json: JSON.stringify(x), keys: Object.keys(x), arr: Array.isArray(x.o.list), spread: { ...x }, back: x };
}
export function mutate(x) { try { x.a = 2; } catch (e) {} return x.a; }
`

func TestReadOnlyThrows(t *testing.T) {
	m, err := LoadModule("ro.js", roSrc)
	if err != nil {
		t.Fatal(err)
	}
	for _, fn := range []string{"write", "del", "nested", "deep"} {
		in := map[string]any{"a": 0, "o": map[string]any{"list": []any{1, 2}}}
		_, err := call(m, fn, ReadOnly(in))
		if err == nil || !strings.Contains(err.Error(), "TypeError") {
			t.Errorf("%s: want TypeError, got %v", fn, err)
		}
		if _, ok := in["a"]; !ok || len(in["o"].(map[string]any)["list"].([]any)) != 2 {
			t.Errorf("%s: Go value changed: %v", fn, in)
		}
	}
}

func TestReadOnlyReads(t *testing.T) {
	m, err := LoadModule("ro.js", roSrc)
	if err != nil {
		t.Fatal(err)
	}
	v, err := call(m, "reads", ReadOnly(map[string]any{"a": 1, "o": map[string]any{"list": []any{1}}}))
	if err != nil {
		t.Fatal(err)
	}
	r := v.(map[string]any)
	if r["json"] != `{"a":1,"o":{"list":[1]}}` || r["arr"] != true || len(r["keys"].([]any)) != 2 {
		t.Errorf("unexpected: %v", r)
	}
	if r["back"].(map[string]any)["a"] != int64(1) {
		t.Errorf("back: %v", r["back"])
	}
}

func TestReadOnlyUnwrappedStaysWritable(t *testing.T) {
	m, err := LoadModule("ro.js", roSrc)
	if err != nil {
		t.Fatal(err)
	}
	if v, err := call(m, "mutate", map[string]any{"a": 1}); err != nil || v != int64(2) {
		t.Fatalf("got %v, %v", v, err)
	}
}

func TestReadOnlyUnmarshalable(t *testing.T) {
	m, err := LoadModule("ro.js", roSrc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := call(m, "reads", ReadOnly(make(chan int))); err == nil {
		t.Fatal("want an error")
	}
}

func TestReadOnlyCallsIndependent(t *testing.T) {
	m, err := LoadModule("ro.js", roSrc)
	if err != nil {
		t.Fatal(err)
	}
	in := map[string]any{"a": 1}
	for range 3 {
		if v, err := call(m, "mutate", ReadOnly(in)); err != nil || v != int64(1) {
			t.Fatalf("got %v, %v", v, err)
		}
	}
}

func TestArgFuncResolvedAfterBind(t *testing.T) {
	m, err := LoadModule("m.js", `export function f(a, b) { return bound + ":" + a.x + ":" + b; } export const o = { g(a) { return a.x; } };`)
	if err != nil {
		t.Fatal(err)
	}
	bind := func(rt *goja.Runtime) error { return rt.Set("bound", "yes") }
	arg := ArgFunc(func(rt *goja.Runtime) (any, error) {
		v, _ := rt.RunString("bound")
		return map[string]any{"x": v.String()}, nil
	})
	ctx := context.Background()
	if v, err := m.Call(ctx, time.Second, "f", bind, arg, "plain"); err != nil || v != "yes:yes:plain" {
		t.Fatalf("Call: %v, %v", v, err)
	}
	if v, err := m.CallPath(ctx, time.Second, "o", []string{"g"}, bind, arg); err != nil || v != "yes" {
		t.Fatalf("CallPath: %v, %v", v, err)
	}
	if v, err := m.CallExpr(ctx, time.Second, "o.g", bind, arg); err != nil || v != "yes" {
		t.Fatalf("CallExpr: %v, %v", v, err)
	}
	bad := ArgFunc(func(*goja.Runtime) (any, error) { return nil, errors.New("boom") })
	if _, err := m.Call(ctx, time.Second, "f", bind, bad, 1); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("error: %v", err)
	}
}
