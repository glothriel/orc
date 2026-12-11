package retry_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/retry"
)

func TestBackoffGrowthAndJitter(t *testing.T) {
	p := retry.Policy{Attempts: 5, Base: 100 * time.Millisecond, Rand: func() float64 { return 0 }}
	require.Zero(t, p.Backoff(1))
	require.Equal(t, 50*time.Millisecond, p.Backoff(2))
	require.Equal(t, 100*time.Millisecond, p.Backoff(3))
	require.Equal(t, 200*time.Millisecond, p.Backoff(4))
	p.Rand = func() float64 { return 0.999999 }
	require.InDelta(t, float64(100*time.Millisecond), float64(p.Backoff(2)), float64(time.Millisecond))
	p.Rand = nil
	for i := 0; i < 50; i++ {
		d := p.Backoff(3)
		require.GreaterOrEqual(t, d, 100*time.Millisecond)
		require.LessOrEqual(t, d, 200*time.Millisecond)
	}
}

func TestDo(t *testing.T) {
	boom := errors.New("boom")
	p := retry.Policy{Attempts: 3, Base: time.Millisecond}
	count := func(transient bool, failures int) (int, error) {
		n := 0
		err := retry.Do(context.Background(), p, func(context.Context, int) (bool, error) {
			n++
			if n <= failures {
				return transient, boom
			}
			return false, nil
		})
		return n, err
	}
	n, err := count(true, 1)
	require.NoError(t, err)
	require.Equal(t, 2, n)
	n, err = count(true, 10)
	require.ErrorIs(t, err, boom)
	require.Equal(t, 3, n)
	n, err = count(false, 10)
	require.ErrorIs(t, err, boom)
	require.Equal(t, 1, n)
}

func TestDoCap(t *testing.T) {
	boom := errors.New("boom")
	p := retry.Policy{Attempts: 5, Base: time.Hour, Cap: time.Minute}
	n := 0
	err := retry.Do(context.Background(), p, func(context.Context, int) (bool, error) { n++; return true, boom })
	require.ErrorIs(t, err, boom)
	require.Equal(t, 1, n)
}

func TestDoContextEnd(t *testing.T) {
	p := retry.Policy{Attempts: 3, Base: time.Hour}
	ctx, cancel := context.WithCancel(context.Background())
	n := 0
	go func() { time.Sleep(20 * time.Millisecond); cancel() }()
	err := retry.Do(ctx, p, func(context.Context, int) (bool, error) { n++; return true, errors.New("x") })
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 1, n)
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		in   string
		want time.Duration
		ok   bool
	}{
		{"5", 5 * time.Second, true},
		{" 0 ", 0, true},
		{"120", retry.MaxRetryAfter, true},
		{"-1", 0, false},
		{"", 0, false},
		{"soon", 0, false},
		{now.Add(10 * time.Second).Format(time.RFC1123), 10 * time.Second, true},
		{now.Add(time.Hour).Format(time.RFC1123), retry.MaxRetryAfter, true},
		{now.Add(-time.Hour).Format(time.RFC1123), 0, true},
	}
	for _, c := range cases {
		d, ok := retry.ParseRetryAfter(c.in, now)
		require.Equal(t, c.ok, ok, c.in)
		require.Equal(t, c.want, d, c.in)
	}
}

func TestGitTransient(t *testing.T) {
	cases := map[string]bool{
		"fatal: unable to access 'http://127.0.0.1:1/x.git/': The requested URL returned error: 503": true,
		"fatal: the remote end hung up unexpectedly\nfatal: early EOF":                               true,
		"error: RPC failed; curl 56 Recv failure: Connection reset by peer":                          true,
		"fatal: unable to access: Failed to connect to 127.0.0.1 port 9 after 0 ms":                  true,
		"fatal: unable to access: The requested URL returned error: 502":                             false,
		"fatal: unable to access: The requested URL returned error: 404":                             false,
		"fatal: Authentication failed for 'http://x/'":                                               false,
		"remote: Repository not found.\nfatal: repository 'http://x/' not found":                     false,
		"HTTP 502": false,
		"":         false,
	}
	for in, want := range cases {
		require.Equal(t, want, retry.GitTransient(in), in)
	}
}

func TestGitNetwork(t *testing.T) {
	for args, want := range map[string]bool{
		"clone a b": true, "-C d fetch origin": true, "-c k=v push o b": true,
		"ls-remote o": true, "-C d rev-parse HEAD": false, "worktree add": false, "": false,
	} {
		require.Equal(t, want, retry.GitNetwork(splitSpace(args)), args)
	}
}

func splitSpace(s string) []string {
	var out []string
	cur := ""
	for _, r := range s {
		if r == ' ' {
			if cur != "" {
				out = append(out, cur)
			}
			cur = ""
			continue
		}
		cur += string(r)
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}

type fakeExec struct {
	results []core.ExecResult
	err     error
	calls   int
}

func (f *fakeExec) Run(context.Context, core.ExecSpec) (core.ExecResult, error) {
	i := min(f.calls, len(f.results)-1)
	f.calls++
	if f.err != nil {
		return core.ExecResult{}, f.err
	}
	return f.results[i], nil
}

func TestRunGit(t *testing.T) {
	transient := core.ExecResult{ExitCode: 128, Stderr: "The requested URL returned error: 503"}
	ok := core.ExecResult{Stdout: "done"}
	fetch := core.ExecSpec{Command: "git", Args: []string{"-C", "d", "fetch"}}

	f := &fakeExec{results: []core.ExecResult{transient, ok}}
	res, err := retry.RunGit(context.Background(), f, fetch)
	require.NoError(t, err)
	require.Equal(t, ok, res)
	require.Equal(t, 2, f.calls)

	f = &fakeExec{results: []core.ExecResult{transient}}
	res, err = retry.RunGit(context.Background(), f, fetch)
	require.NoError(t, err)
	require.Equal(t, transient, res)
	require.Equal(t, 2, f.calls)

	f = &fakeExec{results: []core.ExecResult{{ExitCode: 128, Stderr: "returned error: 404"}}}
	_, err = retry.RunGit(context.Background(), f, fetch)
	require.NoError(t, err)
	require.Equal(t, 1, f.calls)

	boom := errors.New("sandbox gone")
	f = &fakeExec{err: boom}
	_, err = retry.RunGit(context.Background(), f, fetch)
	require.ErrorIs(t, err, boom)
	require.Equal(t, 1, f.calls)

	f = &fakeExec{results: []core.ExecResult{transient}}
	_, err = retry.RunGit(context.Background(), f, core.ExecSpec{Command: "git", Args: []string{"status"}})
	require.NoError(t, err)
	require.Equal(t, 1, f.calls)
}
