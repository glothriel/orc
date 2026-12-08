package bw

import (
	"context"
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

func TestPluginContract(t *testing.T) {
	deps := plugin.PluginDeps{Secrets: secret.NewResolver(sysmem.NewClock(time.Now()))}
	built, err := Plugin().Build(deps, yamlDecoder("{access_token: 'env:BW_TOKEN', cache_ttl: 30s}"))
	require.NoError(t, err)
	require.NotNil(t, built.SecretStore)
	require.Equal(t, 30e9, float64(built.SecretTTL))
	plugin.TestPlugin(t, Plugin(), built)
}

func TestCheckConfig(t *testing.T) {
	for name, cfg := range map[string]string{
		"missing token": "{}",
		"bare token":    "{access_token: abc}",
		"op token":      "{access_token: 'op:v/i/f'}",
		"unknown key":   "{access_token: 'env:X', foo: 1}",
		"bad ttl":       "{access_token: 'env:X', cache_ttl: soon}",
	} {
		require.Error(t, Plugin().Check(yamlDecoder(cfg), nil), name)
	}
	require.NoError(t, Plugin().Check(yamlDecoder("{access_token: 'env:X', api_url: http://a, identity_url: http://b}"), nil))
}

type fakeClient struct{ n int }

func (f *fakeClient) Get(_ context.Context, id string) (string, error) {
	f.n++
	return "v-" + id, nil
}

func TestStoreResolvesThroughClient(t *testing.T) {
	fc := &fakeClient{}
	made := 0
	s := &store{make: func(context.Context) (getter, error) { made++; return fc, nil }}
	r := secret.NewResolver(sysmem.NewClock(time.Now()))
	r.Register("bw", s, secret.DefaultTTL)
	for i := 0; i < 2; i++ {
		v, err := r.Resolve(context.Background(), "bw:abc")
		require.NoError(t, err)
		require.Equal(t, "v-abc", v)
	}
	require.Equal(t, 1, made)
	require.Equal(t, 1, fc.n) // cached
}

func TestStoreLazyTokenError(t *testing.T) {
	deps := plugin.PluginDeps{Secrets: secret.NewResolver(sysmem.NewClock(time.Now()))}
	built, err := Plugin().Build(deps, yamlDecoder("{access_token: 'env:BW_TOKEN_UNSET_XYZ'}"))
	require.NoError(t, err)
	_, err = built.SecretStore.Get(context.Background(), "id")
	require.Error(t, err)
}
