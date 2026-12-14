package js

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/dop251/goja"
)

// Result is the outcome of one test, or of a file that did not load (Name
// empty). Err is empty when the test passed.
type Result struct {
	File string
	Name string // describe names and the test name, joined with " > "
	Line int    // the line of the failure, else of the test call
	Err  string
}

// Passed reports whether the test passed.
func (r Result) Passed() bool { return r.Err == "" }

type testCase struct {
	name string
	line int
	fn   goja.Callable
}

type suite struct {
	r      *Runtime
	groups []string
	tests  []testCase
}

func (s *suite) install() error {
	rt := s.r.rt
	if err := rt.Set("describe", func(call goja.FunctionCall) goja.Value {
		fn, ok := goja.AssertFunction(call.Argument(1))
		if !ok {
			panic(rt.NewTypeError("describe(name, fn): fn is not a function"))
		}
		s.groups = append(s.groups, call.Argument(0).String())
		defer func() { s.groups = s.groups[:len(s.groups)-1] }()
		if _, err := fn(goja.Undefined()); err != nil {
			panic(err)
		}
		return goja.Undefined()
	}); err != nil {
		return fmt.Errorf("describe: %w", err)
	}
	err := rt.Set("test", func(call goja.FunctionCall) goja.Value {
		fn, ok := goja.AssertFunction(call.Argument(1))
		if !ok {
			panic(rt.NewTypeError("test(name, fn): fn is not a function"))
		}
		_, line := firstFrame(rt.CaptureCallStack(0, nil))
		s.tests = append(s.tests, testCase{
			name: strings.Join(append(append([]string(nil), s.groups...), call.Argument(0).String()), " > "),
			line: line,
			fn:   fn,
		})
		return goja.Undefined()
	})
	if err != nil {
		return fmt.Errorf("test: %w", err)
	}
	return nil
}

// firstFrame returns the file and line of the first frame of a JavaScript
// source other than expect.
func firstFrame(frames []goja.StackFrame) (string, int) {
	for _, f := range frames {
		name := f.SrcName()
		if name == "" || name == "<native>" || name == expectSrcName {
			continue
		}
		return name, f.Position().Line
	}
	return "", 0
}

// Run loads each file (absolute paths) in order and runs its tests in the
// order of their registration. A file that fails to load yields one Result
// with an empty Name; the other files still run.
func (r *Runtime) Run(files []string) []Result {
	var out []Result
	for _, file := range files {
		out = append(out, r.runFile(file)...)
	}
	return out
}

func (r *Runtime) runFile(file string) []Result {
	s := r.suite
	s.tests, s.groups = nil, nil
	if err := r.loadFile(file); err != nil {
		msg, line := describeError(err)
		return []Result{{File: file, Line: line, Err: "load: " + msg}}
	}
	tests := s.tests
	s.tests = nil
	var out []Result
	for _, tc := range tests {
		res := Result{File: file, Name: tc.name, Line: tc.line}
		if err := r.runTest(tc); err != nil {
			msg, line := describeError(err)
			res.Err = msg
			if line > 0 {
				res.Line = line
			}
		}
		out = append(out, res)
	}
	return out
}

func (r *Runtime) loadFile(file string) error {
	real, err := filepath.EvalSymlinks(file)
	if err != nil {
		return fmt.Errorf("resolve %s: %w", file, err)
	}
	if !within(r.loader.root, real) {
		return fmt.Errorf("%s is outside the root %s", file, r.loader.root)
	}
	_, err = r.loader.load(real)
	return err
}

func (r *Runtime) runTest(tc testCase) (err error) {
	t := r.rt.NewObject()
	if r.opts.BeforeTest != nil {
		if err := r.opts.BeforeTest(r.rt, t); err != nil {
			return err
		}
	}
	if r.opts.AfterTest != nil {
		defer func() {
			if aerr := r.opts.AfterTest(); aerr != nil && err == nil {
				err = aerr
			}
		}()
	}
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	_, err = tc.fn(goja.Undefined(), t)
	return err
}

// describeError returns the message of a thrown error and the line it was
// thrown at (0 when unknown).
func describeError(err error) (string, int) {
	var ex *goja.Exception
	if !errors.As(err, &ex) {
		return err.Error(), 0
	}
	_, line := firstFrame(ex.Stack())
	if obj, ok := ex.Value().(*goja.Object); ok {
		if m := obj.Get("message"); m != nil {
			name := "Error"
			if n := obj.Get("name"); n != nil {
				name = n.String()
			}
			return name + ": " + m.String(), line
		}
	}
	return ex.Value().String(), line
}
