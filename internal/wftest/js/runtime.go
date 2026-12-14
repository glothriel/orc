// Package js is the JavaScript runtime of workflow tests (goja): CommonJS
// require, test, describe and expect. It has no file, network or process
// access other than require inside a root directory.
package js

import (
	"fmt"

	"github.com/dop251/goja"

	"orc/internal/script"
)

// Options extend the runtime; all fields are optional.
type Options struct {
	// Globals runs once after the base globals are set, to add more.
	Globals func(rt *goja.Runtime) error
	// BeforeTest runs before each test function; t is the argument the test
	// receives, to add fields to.
	BeforeTest func(rt *goja.Runtime, t *goja.Object) error
	// AfterTest runs after each test function, passed or not. Its error
	// fails a test that otherwise passed.
	AfterTest func() error
}

// Runtime is one goja runtime with the module cache of one test run.
type Runtime struct {
	rt     *goja.Runtime
	loader *loader
	opts   Options
	suite  *suite
}

// New creates a runtime whose require reaches only files under root.
func New(root string, opts Options) (*Runtime, error) {
	rt := goja.New()
	if err := script.Deny(rt); err != nil {
		return nil, err
	}
	if _, err := rt.RunProgram(goja.MustCompile(expectSrcName, expectSource, false)); err != nil {
		return nil, fmt.Errorf("expect: %w", err)
	}
	l, err := newLoader(rt, root)
	if err != nil {
		return nil, err
	}
	r := &Runtime{rt: rt, loader: l, opts: opts}
	r.suite = &suite{r: r}
	if err := r.suite.install(); err != nil {
		return nil, err
	}
	if opts.Globals != nil {
		if err := opts.Globals(rt); err != nil {
			return nil, err
		}
	}
	return r, nil
}
