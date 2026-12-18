package plugin

import (
	"sync"

	"orc/internal/cp"
)

// FunctionPool holds the script functions plugins offer to script plugins
// (Contribution.ScriptPluginFunctions), keyed by "<plugin>.<function>". It is
// filled after each Build and read at call time, so build order does not
// matter. It is safe for concurrent use.
type FunctionPool struct {
	mu    sync.RWMutex
	funcs map[string]cp.ScriptFunc
}

// NewFunctionPool returns an empty pool.
func NewFunctionPool() *FunctionPool {
	return &FunctionPool{funcs: map[string]cp.ScriptFunc{}}
}

// Register adds the functions c offers to script plugins; the others of
// c.ScriptFunctions stay out of the pool.
func (p *FunctionPool) Register(c Contribution) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, n := range c.ScriptPluginFunctions {
		if fn, ok := c.ScriptFunctions[n]; ok {
			p.funcs[n] = fn
		}
	}
}

// Lookup returns the offered function called name.
func (p *FunctionPool) Lookup(name string) (cp.ScriptFunc, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	fn, ok := p.funcs[name]
	return fn, ok
}
