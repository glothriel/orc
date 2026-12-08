package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/secret"
	sysmem "orc/internal/sys/memory"
)

type flakyStore struct {
	val string
	err error
}

func (f *flakyStore) Get(context.Context, string) (string, error) { return f.val, f.err }

func TestEdgeTokensLazy(t *testing.T) {
	var cfg cpConfig
	cfg.Edges = append(cfg.Edges, struct {
		ID    string `yaml:"id"`
		Token string `yaml:"token"`
	}{"e1", "vault:k"})
	clock := sysmem.NewClock(time.Unix(0, 0))
	r := secret.NewResolver(clock)
	store := &flakyStore{err: errors.New("unreachable")}
	r.Register("vault", store, time.Minute)
	var cur *secret.Resolver
	ids, lookup, err := edgeTokens(cfg, func() *secret.Resolver { return cur })
	require.NoError(t, err) // no store is called at start
	require.Equal(t, []string{"e1"}, ids)

	_, err = lookup(t.Context(), "e1")
	require.ErrorContains(t, err, "starting")
	cur = r
	_, err = lookup(t.Context(), "e1")
	require.ErrorContains(t, err, "unreachable")
	store.err, store.val = nil, "tok"
	clock.Advance(secret.FailureTTL)
	v, err := lookup(t.Context(), "e1")
	require.NoError(t, err)
	require.Equal(t, "tok", v)
}

func TestEnvToken(t *testing.T) {
	t.Setenv("ORC_TEST_T", "v")
	v, err := envToken("cp.token", "env:ORC_TEST_T")
	require.NoError(t, err)
	require.Equal(t, "v", v)
	_, err = envToken("cp.token", "env:ORC_TEST_NOPE")
	require.ErrorContains(t, err, "ORC_TEST_NOPE is not set")
	_, err = envToken("cp.token", "bwserve:x")
	require.ErrorContains(t, err, "the edge has no stores")
	_, err = envToken("cp.token", "bare")
	require.Error(t, err)
	_, err = cliPassword("env:ORC_TEST_NOPE")
	require.ErrorContains(t, err, "env:ORC_TEST_NOPE")
}
