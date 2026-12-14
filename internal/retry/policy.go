// Package retry holds the one retry policy of the control plane's egress
// handler and the worker's network git operations, and the classifier of git
// failures that the policy applies to.
package retry

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"time"
)

// MaxRetryAfter bounds a wait taken from a Retry-After header.
const MaxRetryAfter = 30 * time.Second

// Policy says how often and how long an operation is repeated.
type Policy struct {
	// Attempts is the total number of attempts, the first included.
	Attempts int
	// Base is the backoff before the second attempt; it doubles for each
	// further one.
	Base time.Duration
	// Cap limits the time from the start of the first attempt; zero means no
	// cap. A wait that would end after it is not started.
	Cap time.Duration
	// Rand returns a number in [0, 1) for the jitter; nil uses math/rand.
	Rand func() float64
}

// ProxyPolicy is the policy of the control plane's egress handler: 3 attempts,
// 200 ms base backoff.
func ProxyPolicy() Policy {
	return Policy{Attempts: 3, Base: 200 * time.Millisecond}
}

// WorkspacePolicy is the policy of the worker's network git operations: 2
// attempts, 2 s base backoff, one minute from the start of the first attempt.
func WorkspacePolicy() Policy {
	return Policy{Attempts: 2, Base: 2 * time.Second, Cap: time.Minute}
}

// Backoff returns the wait before attempt n (n >= 2): Base doubled for each
// attempt after the second, scaled by a jitter between one half and one.
func (p Policy) Backoff(n int) time.Duration {
	if n < 2 || p.Base <= 0 {
		return 0
	}
	d := p.Base
	for i := 2; i < n && d < time.Hour; i++ {
		d *= 2
	}
	r := p.Rand
	if r == nil {
		r = rand.Float64
	}
	return time.Duration(float64(d) * (0.5 + r()/2))
}

// Do calls fn until it succeeds, reports a failure that is not transient, the
// attempts run out, the next wait would pass the cap, or ctx ends. fn gets the
// attempt number from 1 and returns whether its failure is transient and the
// error. Do returns the error of the last attempt, or ctx's error when ctx
// ended during a wait.
func Do(ctx context.Context, p Policy, fn func(ctx context.Context, attempt int) (transient bool, err error)) error {
	start := time.Now()
	for attempt := 1; ; attempt++ {
		transient, err := fn(ctx, attempt)
		if err == nil || !transient || attempt >= p.Attempts || ctx.Err() != nil {
			return err
		}
		wait := p.Backoff(attempt + 1)
		if p.Cap > 0 && time.Since(start)+wait > p.Cap {
			return err
		}
		if !Sleep(ctx, wait) {
			return fmt.Errorf("retry wait: %w", ctx.Err())
		}
	}
}

// Sleep waits d and reports false when ctx ended first.
func Sleep(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// ParseRetryAfter reads a Retry-After value, seconds or an HTTP date, and
// bounds it by MaxRetryAfter. ok is false for an empty or unreadable value;
// a date in the past gives zero.
func ParseRetryAfter(v string, now time.Time) (d time.Duration, ok bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, false
	}
	if n, err := strconv.ParseInt(v, 10, 64); err == nil {
		if n < 0 {
			return 0, false
		}
		if n > int64(MaxRetryAfter/time.Second) {
			return MaxRetryAfter, true
		}
		return time.Duration(n) * time.Second, true
	}
	t, err := time.Parse(time.RFC1123, v)
	if err != nil {
		t, err = time.Parse(time.RFC850, v)
	}
	if err != nil {
		t, err = time.Parse(time.ANSIC, v)
	}
	if err != nil {
		return 0, false
	}
	d = t.Sub(now)
	if d < 0 {
		d = 0
	}
	return min(d, MaxRetryAfter), true
}
