package js

import (
	"fmt"
	"time"

	"github.com/dop251/goja"

	"orc/internal/nodes"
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

// parseDuration reads a duration as workflows write it ("14d", "1h30m",
// "48h") or a number of milliseconds; zero is valid, a negative one is not.
func parseDuration(v goja.Value) (time.Duration, error) {
	if v == nil || goja.IsUndefined(v) {
		return 0, fmt.Errorf("a duration such as \"10m\" is needed")
	}
	var d time.Duration
	if s, ok := v.Export().(string); ok {
		var err error
		if d, err = nodes.ParseRenderedDuration(s); err != nil {
			return 0, fmt.Errorf("invalid duration %q (use 14d, 1h30m, 48h)", s)
		}
	} else {
		d = time.Duration(v.ToInteger()) * time.Millisecond
	}
	if d < 0 {
		return 0, fmt.Errorf("invalid duration %q: negative", v.String())
	}
	return d, nil
}
