package js

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dop251/goja"
)

func newRT(t *testing.T, root string, opts Options) *Runtime {
	t.Helper()
	r, err := New(root, opts)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func eval(t *testing.T, r *Runtime, src string) (goja.Value, error) {
	t.Helper()
	return r.rt.RunString(src)
}

func TestRequire(t *testing.T) {
	root, _ := filepath.Abs("testdata")
	mods := filepath.Join(root, "mods")
	r := newRT(t, root, Options{})
	req := r.loader.requireFor(mods, filepath.Join(mods, "x.js"))
	_ = r.rt.Set("req", req)

	v, err := eval(t, r, `req("./a.js").b + ":" + req("./a.js").name + ":" + req("./fn.js")()`)
	if err != nil || v.String() != "42:a:fn" {
		t.Fatalf("got %v, %v", v, err)
	}
	// cached: b.js ran once
	v, _ = eval(t, r, `req("./sub/b.js") === req("./sub/../sub/b.js")`)
	if !v.ToBoolean() {
		t.Fatalf("module not cached")
	}
	v, err = eval(t, r, `req("./cycle_a.js").fromB`)
	if err != nil || v.ToInteger() != 1 {
		t.Fatalf("cycle: %v, %v", v, err)
	}
	narrow := newRT(t, mods, Options{})
	_ = narrow.rt.Set("req", narrow.loader.requireFor(mods, filepath.Join(mods, "x.js")))
	if _, err := eval(t, narrow, `req("./sub/outside.js")`); err == nil || !strings.Contains(err.Error(), "outside the root") {
		t.Errorf("outside the root: %v", err)
	}
	for src, want := range map[string]string{
		`req("./missing.js")`:     "file not found",
		`req("./missing")`:        "file not found",
		`req("../../outside.js")`: "outside the root",
		`req("lodash")`:           "only relative",
		`req("/etc/passwd")`:      "only relative",
	} {
		_, err := eval(t, r, src)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %v, want %q", src, err, want)
		}
	}
	// the error names the requiring file
	_, err = eval(t, r, `req("./missing.js")`)
	if !strings.Contains(err.Error(), "missing.js") {
		t.Errorf("error %v lacks the requiring file", err)
	}
}

func TestDeniedAndNoAmbient(t *testing.T) {
	r := newRT(t, t.TempDir(), Options{})
	for _, src := range []string{"Math.random()", "new Date()", "eval('1')", "new Function('1')"} {
		if _, err := eval(t, r, src); err == nil {
			t.Errorf("%s was allowed", src)
		}
	}
	for _, name := range []string{"process", "fs", "fetch", "XMLHttpRequest", "setTimeout"} {
		v, _ := eval(t, r, "typeof "+name)
		if v.String() != "undefined" {
			t.Errorf("%s is defined", name)
		}
	}
}

func TestExpect(t *testing.T) {
	r := newRT(t, t.TempDir(), Options{})
	ok := []string{
		`expect(1).toBe(1)`, `expect(1).not.toBe(2)`,
		`expect({a:[1,{b:2}]}).toEqual({a:[1,{b:2}]})`, `expect({a:1}).not.toEqual({a:2})`,
		`expect([1,2]).toContain(2)`, `expect("abc").toContain("b")`, `expect([{a:1}]).toContain({a:1})`,
		`expect({a:1,b:{c:2,d:3}}).toMatchObject({b:{c:2}})`, `expect({a:1}).not.toMatchObject({a:2})`,
		`expect(1).toBeTruthy()`, `expect(0).not.toBeTruthy()`,
		`expect(() => { throw new Error("bad thing"); }).toThrow("bad")`,
		`expect(() => {}).not.toThrow()`,
	}
	for _, src := range ok {
		if _, err := eval(t, r, src); err != nil {
			t.Errorf("%s: %v", src, err)
		}
	}
	bad := map[string]string{
		`expect(1).toBe(2)`:                  "expected 1 to be 2",
		`expect(1).not.toBe(1)`:              "expected 1 not to be 1",
		`expect({a:1}).toEqual({a:2})`:       `expected {"a":1} to equal {"a":2}`,
		`expect([1]).toContain(3)`:           "to contain 3",
		`expect({a:1}).toMatchObject({b:1})`: "to match object",
		`expect(0).toBeTruthy()`:             "to be truthy",
		`expect(() => {}).toThrow()`:         "did not throw",
	}
	for src, want := range bad {
		_, err := eval(t, r, src)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %v, want %q", src, err, want)
		}
	}
}

func TestSuiteReports(t *testing.T) {
	root, _ := filepath.Abs("testdata/suite")
	files, err := Discover([]string{root})
	if err != nil {
		t.Fatal(err)
	}
	// the suite requires ../mods, so use the testdata root
	r := newRT(t, filepath.Dir(root), Options{})
	res := r.Run(files)
	type row struct {
		name string
		ok   bool
		line int
	}
	var got []row
	for _, x := range res {
		got = append(got, row{filepath.Base(x.File) + ":" + x.Name, x.Passed(), x.Line})
	}
	want := []row{
		{"a.test.js:group > passes", true, 3},
		{"a.test.js:group > fails", false, 4},
		{"a.test.js:group > throws", false, 5},
		{"a.test.js:group > after", true, 6},
		{"broken.test.js:", false, 1},
		{"c.test.js:ok", true, 1},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v", res)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("result %d: got %+v want %+v (%s)", i, got[i], want[i], res[i].Err)
		}
	}
	if !strings.Contains(res[1].Err, "expected 1 to be 2") || !strings.Contains(res[2].Err, "boom") ||
		!strings.Contains(res[4].Err, "file not found") {
		t.Errorf("messages: %+v", res)
	}
}

func TestHooks(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "h.test.js")
	if err := os.WriteFile(file, []byte(`test("t", (t) => { expect(extra()).toBe(7); expect(t.clock).toBe("c"); });`), 0o600); err != nil {
		t.Fatal(err)
	}
	after := 0
	r := newRT(t, dir, Options{
		Globals:    func(rt *goja.Runtime) error { return rt.Set("extra", func() int { return 7 }) },
		BeforeTest: func(rt *goja.Runtime, o *goja.Object) error { return o.Set("clock", "c") },
		AfterTest:  func() error { after++; return nil },
	})
	res := r.Run([]string{file})
	if len(res) != 1 || !res[0].Passed() || after != 1 {
		t.Fatalf("%+v after=%d", res, after)
	}
}

func TestDiscover(t *testing.T) {
	root, _ := filepath.Abs("testdata")
	got, err := Discover([]string{filepath.Join(root, "suite"), filepath.Join(root, "suite", "c.test.js"), filepath.Join(root, "suite", "helper.js")})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, g := range got {
		names = append(names, filepath.Base(g))
	}
	if strings.Join(names, ",") != "a.test.js,broken.test.js,c.test.js" {
		t.Errorf("got %v", names)
	}
	if _, err := Discover([]string{filepath.Join(root, "missing")}); err == nil {
		t.Error("missing path accepted")
	}
	rt, err := Root([]string{filepath.Join(root, "suite", "a.test.js"), filepath.Join(root, "mods")})
	if err != nil || rt != root {
		t.Errorf("root %q, %v", rt, err)
	}
}
