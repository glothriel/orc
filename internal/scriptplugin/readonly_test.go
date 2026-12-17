package scriptplugin

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/plugin"
	"orc/internal/secret"
	sysmem "orc/internal/sys/memory"
)

const writerJS = `
export const configSchema = { type: "object", properties: { tags: { type: "array" }, a: { type: "object" } } };
export const nodes = {
  poke: {
    params: { type: "object", additionalProperties: false },
    async run(cfg, params) {
      const out = {};
      for (const [k, f] of Object.entries({
        set: () => { cfg.a.b = 1; },
        push: () => { cfg.tags.push("x"); },
        del: () => { delete cfg.a; },
      })) {
        try { f(); out[k] = "no throw"; } catch (e) { out[k] = e instanceof TypeError ? "TypeError" : String(e); }
      }
      out.copy = { ...cfg }.tags.length;
      return { output: out };
    },
  },
};
`

// Writes to cfg throw a TypeError, 16 concurrent calls neither crash nor
// change the config.
func TestConfigIsReadOnlyConcurrently(t *testing.T) {
	ps, err := Load(writeDir(t, map[string]string{"writer.js": writerJS}))
	require.NoError(t, err)
	clock := sysmem.NewClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	conf := map[string]any{"tags": []any{"t"}, "a": map[string]any{"b": 0}}
	c, err := ps[0].Build(plugin.PluginDeps{Clock: clock, Secrets: secret.NewResolver(clock)}, mapDecoder(conf))
	require.NoError(t, err)

	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, err := exec2(c.NodeTypes["writer.poke"], "writer.poke")
			if err == nil {
				b, _ := json.Marshal(out.Output)
				if string(b) != `{"copy":1,"del":"TypeError","push":"TypeError","set":"TypeError"}` {
					err = fmt.Errorf("output %s", b)
				}
			}
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	b, _ := json.Marshal(conf)
	require.JSONEq(t, `{"tags":["t"],"a":{"b":0}}`, string(b))
}
