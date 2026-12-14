package js

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/dop251/goja"
)

// loader is a small CommonJS loader: relative paths only, one cache per
// loader, nothing outside root, no node_modules.
type loader struct {
	rt      *goja.Runtime
	root    string // resolved (symlinks) absolute root
	modules map[string]*goja.Object
}

func newLoader(rt *goja.Runtime, root string) (*loader, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("root %s: %w", root, err)
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, fmt.Errorf("root %s: %w", root, err)
	}
	return &loader{rt: rt, root: resolved, modules: map[string]*goja.Object{}}, nil
}

// resolve maps spec, relative to the directory dir, to a file inside root.
func (l *loader) resolve(dir, spec string) (string, error) {
	if !strings.HasPrefix(spec, "./") && !strings.HasPrefix(spec, "../") {
		return "", fmt.Errorf("only relative paths are supported (starting with ./ or ../)")
	}
	target := filepath.Join(dir, spec)
	for _, cand := range []string{target, target + ".js"} {
		info, err := os.Stat(cand)
		if err != nil || info.IsDir() {
			continue
		}
		real, err := filepath.EvalSymlinks(cand)
		if err != nil {
			return "", fmt.Errorf("resolve %s: %w", cand, err)
		}
		if !within(l.root, real) {
			return "", fmt.Errorf("outside the root %s", l.root)
		}
		return real, nil
	}
	if !within(l.root, target) {
		return "", fmt.Errorf("outside the root %s", l.root)
	}
	return "", fmt.Errorf("file not found")
}

// load runs the module at the absolute path (once) and returns its
// module object. A cycle sees the exports so far.
func (l *loader) load(path string) (*goja.Object, error) {
	if m, ok := l.modules[path]; ok {
		return m, nil
	}
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	prg, err := goja.Compile(path, "(function (exports, require, module, __filename, __dirname) {"+string(src)+"\n})", false)
	if err != nil {
		return nil, fmt.Errorf("compile: %w", err)
	}
	fnv, err := l.rt.RunProgram(prg)
	if err != nil {
		return nil, fmt.Errorf("compile: %w", err)
	}
	fn, _ := goja.AssertFunction(fnv)
	module := l.rt.NewObject()
	exports := l.rt.NewObject()
	_ = module.Set("exports", exports)
	l.modules[path] = module
	dir := filepath.Dir(path)
	_, err = fn(goja.Undefined(), exports, l.requireFor(dir, path), module, l.rt.ToValue(path), l.rt.ToValue(dir))
	if err != nil {
		delete(l.modules, path)
		return nil, err
	}
	return module, nil
}

// requireFor builds the require function of the module at file in dir.
func (l *loader) requireFor(dir, file string) goja.Value {
	return l.rt.ToValue(func(call goja.FunctionCall) goja.Value {
		spec := call.Argument(0).String()
		path, err := l.resolve(dir, spec)
		if err != nil {
			panic(l.rt.NewGoError(fmt.Errorf("require(%q) in %s: %w", spec, file, err)))
		}
		m, err := l.load(path)
		if err != nil {
			var ex *goja.Exception
			if errors.As(err, &ex) {
				panic(ex)
			}
			panic(l.rt.NewGoError(fmt.Errorf("require(%q) in %s: %w", spec, file, err)))
		}
		return m.Get("exports")
	})
}
