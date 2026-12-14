package js

import (
	"fmt"
	"time"

	"github.com/dop251/goja"
)

// clock is t.clock: advance moves the fake clock of the workflow runs the
// test started, which fires the wait timeouts that fall due.
func (b *Bindings) clock() *goja.Object {
	o := b.rt.NewObject()
	_ = o.Set("advance", func(call goja.FunctionCall) goja.Value {
		d, err := parseDuration(call.Argument(0))
		if err != nil {
			b.throw(fmt.Errorf("t.clock.advance: %w", err))
		}
		if len(b.sessions) == 0 {
			b.throw(fmt.Errorf("t.clock.advance: the test has not called runWorkflow"))
		}
		for _, s := range b.sessions {
			if err := s.sess.Advance(d); err != nil {
				b.throw(fmt.Errorf("t.clock.advance: %w", err))
			}
			s.changed()
			if err := s.check(); err != nil {
				b.throw(err)
			}
		}
		return goja.Undefined()
	})
	return o
}

// parseDuration reads "10m", "48h" (Go syntax) or a number of milliseconds.
func parseDuration(v goja.Value) (time.Duration, error) {
	if v == nil || goja.IsUndefined(v) {
		return 0, fmt.Errorf("a duration such as \"10m\" is needed")
	}
	if _, ok := v.Export().(string); !ok {
		return time.Duration(v.ToInteger()) * time.Millisecond, nil
	}
	d, err := time.ParseDuration(v.String())
	if err != nil || d < 0 {
		return 0, fmt.Errorf("invalid duration %q (use 10m, 48h)", v.String())
	}
	return d, nil
}
