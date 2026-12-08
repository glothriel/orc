//go:build op

package op

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/goccy/go-yaml"
	"github.com/stretchr/testify/require"

	"orc/internal/plugin"
	"orc/internal/secret"
	sysmem "orc/internal/sys/memory"
)

type yamlDecoder string

func (d yamlDecoder) Decode(v any) error {
	return yaml.UnmarshalWithOptions([]byte(d), v, yaml.DisallowUnknownField())
}

type fakeClient struct{}

func (f fakeClient) Resolve(_ context.Context, ref string) (string, error) {
	if strings.Contains(ref, "bad") {
		return "", errors.New("item not found")
	}
	return "value-of-" + ref, nil
}

func TestPluginContract(t *testing.T) {
	t.Setenv("OP_TOKEN", "t")
	built, err := Plugin().Build(plugin.PluginDeps{Secrets: secret.NewResolver(sysmem.NewClock(time.Unix(0, 0)))},
		yamlDecoder("{token: 'env:OP_TOKEN', cache_ttl: 5m}"))
	require.NoError(t, err)
	require.Equal(t, 5*time.Minute, built.SecretTTL)
	plugin.TestPlugin(t, Plugin(), built)
}

func TestCheck(t *testing.T) {
	refs := secret.NewChecker([]string{"op"}, []string{"op"})
	require.NoError(t, Plugin().Check(yamlDecoder("{token: 'env:X'}"), refs))
	require.Error(t, Plugin().Check(yamlDecoder("{token: 'env:X', extra: 1}"), refs))
	require.Error(t, Plugin().Check(yamlDecoder("{token: 'bwserve:abc'}"), refs))
	require.Error(t, Plugin().Check(yamlDecoder("{token: X}"), refs))
	require.Error(t, Plugin().Check(yamlDecoder("{}"), refs))
	require.Error(t, Plugin().Check(yamlDecoder("{token: 'env:X', cache_ttl: soon}"), refs))
}

func TestStoreReusesClient(t *testing.T) {
	var n atomic.Int32
	s := NewStore(func(context.Context) (Client, error) { n.Add(1); return fakeClient{}, nil })
	v, err := s.Get(context.Background(), "v/i/f")
	require.NoError(t, err)
	require.Equal(t, "value-of-op://v/i/f", v)
	_, err = s.Get(context.Background(), "v/i/g")
	require.NoError(t, err)
	require.EqualValues(t, 1, n.Load())
}

func TestStoreConcurrentFirstUse(t *testing.T) {
	var n atomic.Int32
	release := make(chan struct{})
	s := NewStore(func(context.Context) (Client, error) { n.Add(1); <-release; return fakeClient{}, nil })
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.Get(context.Background(), "v/i/f")
			require.NoError(t, err)
		}()
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	require.EqualValues(t, 1, n.Load())
}

func TestStoreRetriesAfterFailure(t *testing.T) {
	var n atomic.Int32
	s := NewStore(func(context.Context) (Client, error) {
		if n.Add(1) == 1 {
			return nil, errors.New("boom")
		}
		return fakeClient{}, nil
	})
	_, err := s.Get(context.Background(), "v/i/f")
	require.ErrorContains(t, err, "op:v/i/f")
	require.ErrorContains(t, err, "boom")
	_, err = s.Get(context.Background(), "v/i/f")
	require.NoError(t, err)
	require.EqualValues(t, 2, n.Load())
}

func TestStoreErrorNamesRef(t *testing.T) {
	s := NewStore(func(context.Context) (Client, error) { return fakeClient{}, nil })
	_, err := s.Get(context.Background(), "v/bad/f")
	require.ErrorContains(t, err, "op:v/bad/f")
}

func TestStoreTTLThroughResolver(t *testing.T) {
	clock := sysmem.NewClock(time.Unix(0, 0))
	var gets atomic.Int32
	s := NewStore(func(context.Context) (Client, error) { gets.Add(1); return fakeClient{}, nil })
	r := secret.NewResolver(clock)
	r.Register("op", s, time.Minute)
	_, err := r.Resolve(context.Background(), "op:v/i/f")
	require.NoError(t, err)
	_, err = r.Resolve(context.Background(), "op:v/i/f")
	require.NoError(t, err)
	require.EqualValues(t, 1, gets.Load())
}
