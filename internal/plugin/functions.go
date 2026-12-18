package plugin

import (
	"sync"

	"orc/internal/cp"
)

// FunctionPool holds the script functions of all plugins
// (Contribution.ScriptFunctions), keyed by "<plugin>.<function>"; proxy
// scripts and script plugins call them. It is filled after each Build and
// read at call time, so build order does not matter. It is safe for concurrent use.
type FunctionPool struct {
	mu    sync.RWMutex
	funcs map[string]cp.ScriptFunc
}

// NewFunctionPool returns an empty pool.
func NewFunctionPool() *FunctionPool {
	return &FunctionPool{funcs: map[string]cp.ScriptFunc{}}
}

// Register adds the script functions of c.
func (p *FunctionPool) Register(c Contribution) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for n, fn := range c.ScriptFunctions {
		p.funcs[n] = fn
	}
}

// Lookup returns the function called name.
func (p *FunctionPool) Lookup(name string) (cp.ScriptFunc, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	fn, ok := p.funcs[name]
	return fn, ok
}
