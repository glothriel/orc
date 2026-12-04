package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/integrations/github"
	"orc/internal/integrations/github/fake"
	sysmem "orc/internal/sys/memory"
)

func TestEnsureLabels(t *testing.T) {
	ctx := context.Background()
	defs := []core.Definition{{Name: "a", Labels: []string{"x", "y"}}, {Name: "b", Labels: []string{"y", "z"}}, {Name: "c"}}
	setup := func(t *testing.T) (*fake.GitHub, *integrations) {
		gh := fake.New(sysmem.NewClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)), "bot", "tok")
		t.Cleanup(gh.Close)
		c := github.NewClient(gh.Server().URL, "tok", nil)
		return gh, &integrations{github: &githubDeps{labels: github.NewLabels(c, []string{"org/api"})}}
	}

	t.Run("union created once", func(t *testing.T) {
		gh, ints := setup(t)
		ensureLabels(ctx, ints, defs, slog.New(slog.DiscardHandler))
		ensureLabels(ctx, ints, defs, slog.New(slog.DiscardHandler))
		require.Len(t, gh.Labels("org/api"), 3)
	})

	t.Run("failure warns", func(t *testing.T) {
		gh, ints := setup(t)
		gh.DenyLabels("org/api")
		var buf bytes.Buffer
		ensureLabels(ctx, ints, defs, slog.New(slog.NewTextHandler(&buf, nil)))
		require.Contains(t, buf.String(), "level=WARN")
		require.Contains(t, buf.String(), "installing labels failed")
	})

	t.Run("no github or no labels makes no call", func(t *testing.T) {
		ensureLabels(ctx, &integrations{}, defs, slog.New(slog.DiscardHandler))
		ensureLabelsWith(ctx, failingEnsurer{t}, []core.Definition{{Name: "a"}}, slog.New(slog.DiscardHandler))
	})
}

type failingEnsurer struct{ t *testing.T }

func (f failingEnsurer) Ensure(context.Context, []string) error {
	f.t.Fatal("Ensure called")
	return errors.New("unreachable")
}
