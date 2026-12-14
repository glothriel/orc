// Package script compiles and runs the inline JavaScript function bodies of
// orc (goja) with an interrupt timeout that counts only the time spent in
// JavaScript, not in the Go helpers the script calls. A Script owns one goja
// runtime, created at compile time, and serializes its runs.
package script

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/dop251/goja"
)

// The three failures of a script; the errors returned wrap them.
var (
	// ErrCompile means the body or the parameter names do not compile.
	ErrCompile = errors.New("script does not compile")
	// ErrThrown means the script threw an error.
	ErrThrown = errors.New("script failed")
	// ErrTimeout means the JavaScript execution exceeded its timeout.
	ErrTimeout = errors.New("script timed out")
)

const prelude = `(function (g) {
  var deny = function (name) {
    return function () { throw new Error(name + " is not allowed in scripts"); };
  };
  Math.random = deny("Math.random");
  g.eval = deny("eval");
  var RealDate = Date;
  var denyNow = deny("new Date()");
  var D = function (a, b, c, d, e, f, h) {
    if (!new.target) { return deny("Date()")(); }
    if (arguments.length === 0) { return denyNow(); }
    return new RealDate(...arguments);
  };
  D.prototype = RealDate.prototype;
  D.parse = RealDate.parse;
  D.UTC = RealDate.UTC;
  D.now = deny("Date.now");
  RealDate.prototype.constructor = D;
  g.Date = D;
  var F = deny("Function");
  F.prototype = Function.prototype;
  Function.prototype.constructor = F;
  g.Function = F;
})(this);`

// Deny installs the determinism prelude on rt: Math.random, Date (the
// clock reading forms), eval and Function throw. It is the one list of what
// JavaScript of orc may not do; every runtime of orc calls it.
func Deny(rt *goja.Runtime) error {
	if _, err := rt.RunString(prelude); err != nil {
		return fmt.Errorf("prelude: %w", err)
	}
	return nil
}

// Script is a compiled function body. It is safe for concurrent use; runs
// are serialized.
type Script struct {
	label  string
	params []string

	mu  sync.Mutex
	rt  *goja.Runtime
	fn  goja.Callable
	clk *clock // the clock of the run in progress, guarded by mu
}

// Compile compiles body as the body of a function with the named params.
// label names the script in errors.
func Compile(label string, params []string, body string) (*Script, error) {
	rt := goja.New()
	if err := Deny(rt); err != nil {
		return nil, fmt.Errorf("%s: %w", label, err)
	}
	if err := rt.Set("btoa", btoa()); err != nil {
		return nil, fmt.Errorf("%s: %w", label, err)
	}
	src := "(function (" + strings.Join(params, ", ") + ") {\n\"use strict\";\n" + body + "\n})"
	prg, err := goja.Compile(label, src, false)
	if err != nil {
		return nil, fmt.Errorf("%s: %w: %w", label, ErrCompile, err)
	}
	v, err := rt.RunProgram(prg)
	if err != nil {
		return nil, fmt.Errorf("%s: %w: %w", label, ErrCompile, err)
	}
	fn, ok := goja.AssertFunction(v)
	if !ok {
		return nil, fmt.Errorf("%s: %w: not a function", label, ErrCompile)
	}
	return &Script{label: label, params: append([]string(nil), params...), rt: rt, fn: fn}, nil
}

func btoa() func(string) (string, error) {
	return func(s string) (string, error) {
		b := make([]byte, 0, len(s))
		for _, r := range s {
			if r > 0xff {
				return "", errors.New("btoa: string contains characters outside Latin1")
			}
			b = append(b, byte(r))
		}
		return base64.StdEncoding.EncodeToString(b), nil
	}
}

// Run calls the function. bind sets the scope on the runtime (rt.Set); each
// parameter name is then read from the global scope as its argument, and
// the globals are not cleared afterwards. The result is converted to Go
// values (goja Export). The timeout counts JavaScript execution only.
func (s *Script) Run(ctx context.Context, timeout time.Duration, bind func(rt *goja.Runtime) error) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if bind != nil {
		if err := bind(s.rt); err != nil {
			return nil, fmt.Errorf("%s: bind: %w", s.label, err)
		}
	}
	args := make([]goja.Value, len(s.params))
	for i, p := range s.params {
		if v := s.rt.Get(p); v != nil {
			args[i] = v
		} else {
			args[i] = goja.Undefined()
		}
	}
	clk := newClock(s.rt, timeout)
	s.clk = clk
	stop := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			clk.interrupt(ctx.Err())
		case <-stop:
		}
	}()
	v, err := s.fn(goja.Undefined(), args...)
	close(stop)
	clk.finish()
	s.clk = nil
	s.rt.ClearInterrupt()
	if err != nil {
		return nil, s.mapError(err)
	}
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return nil, nil
	}
	return v.Export(), nil
}

func (s *Script) mapError(err error) error {
	var interrupted *goja.InterruptedError
	if errors.As(err, &interrupted) {
		if cause, ok := interrupted.Value().(error); ok && !errors.Is(cause, errTimer) {
			return fmt.Errorf("%s: interrupted: %w", s.label, cause)
		}
		return fmt.Errorf("%s: %w", s.label, ErrTimeout)
	}
	return fmt.Errorf("%s: %w: %w", s.label, ErrThrown, err)
}

// Helper wraps a Go function that a script calls, so that the time it takes
// does not count against the timeout: the clock stops during the call and
// resumes with the time left. A panic of fn (rt.Interrupt, goja throws)
// propagates after the clock resumed.
func (s *Script) Helper(fn func(call goja.FunctionCall) goja.Value) func(call goja.FunctionCall) goja.Value {
	return func(call goja.FunctionCall) goja.Value {
		// Run holds mu while the script runs, so s.clk is the live clock.
		clk := s.clk
		if clk == nil {
			return fn(call)
		}
		clk.pause()
		defer clk.resume()
		return fn(call)
	}
}

var errTimer = errors.New("timeout")

// clock interrupts the runtime when the JavaScript time is spent.
type clock struct {
	rt *goja.Runtime

	mu        sync.Mutex
	remaining time.Duration
	started   time.Time
	timer     *time.Timer
	done      bool
}

func newClock(rt *goja.Runtime, timeout time.Duration) *clock {
	c := &clock{rt: rt, remaining: timeout}
	c.mu.Lock()
	c.startLocked()
	c.mu.Unlock()
	return c
}

func (c *clock) startLocked() {
	c.started = time.Now()
	c.timer = time.AfterFunc(c.remaining, func() { c.interrupt(errTimer) })
}

func (c *clock) interrupt(cause error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.done {
		c.rt.Interrupt(cause)
	}
}

func (c *clock) pause() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.timer == nil {
		return
	}
	c.timer.Stop()
	c.timer = nil
	c.remaining -= time.Since(c.started)
	if c.remaining < 0 {
		c.remaining = 0
	}
}

func (c *clock) resume() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.done || c.timer != nil {
		return
	}
	c.startLocked()
}

func (c *clock) finish() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.done = true
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
}
