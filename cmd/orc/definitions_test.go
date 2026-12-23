package main

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

func TestCoreConfigDefsAreTheDecodedTypes(t *testing.T) {
	want := map[string]reflect.Type{
		"orc.yaml":    reflect.TypeOf(cpConfig{}),
		"worker.yaml": reflect.TypeOf(workerConfig{}),
	}
	got := map[string]reflect.Type{}
	for _, c := range coreDefinitions().Configs {
		got[c.File] = reflect.TypeOf(c.Struct)
	}
	// loadCPConfig and loadWorkerConfig decode into exactly these types
	require.Equal(t, want, got)
}

func TestCoreConfigKeysAreDocumented(t *testing.T) {
	for _, c := range coreDefinitions().Configs {
		keys, err := core.KeysOf(c.Struct)
		require.NoError(t, err, c.File)
		paths := map[string]bool{}
		for _, k := range keys {
			require.NotEmpty(t, k.Doc, k.Path)
			paths[k.Path] = true
		}
		for _, p := range map[string][]string{
			"orc.yaml":    {"listen.http", "workflows_dir", "auth.proxy.email_header", "workers[].token", "proxies", "plugins", "dbos.poll_interval"},
			"worker.yaml": {"id", "cp.token", "agents.<name>.command", "sandbox.proxies[].hosts", "sandbox.firecracker.images", "git_identity.email"},
		}[c.File] {
			require.True(t, paths[p], "%s lacks %s", c.File, p)
		}
	}
}

func TestCoreEventsAndStore(t *testing.T) {
	defs := coreDefinitions()
	types := map[string]core.EventDef{}
	for _, e := range defs.Events {
		types[e.Type] = e
	}
	require.Contains(t, types, "chat.feedback")
	require.Contains(t, types, "cron.fired")
	require.NotEmpty(t, types["chat.feedback"].Data)
	require.NotEmpty(t, types["cron.fired"].Data)
	require.Len(t, defs.Stores, 1)
	require.Equal(t, "env", defs.Stores[0].Name)
}
