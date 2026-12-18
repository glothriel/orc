package plugin

import (
	"context"
	"testing"

	"orc/internal/cp"
)

func TestFunctionPool(t *testing.T) {
	fn := func(context.Context, []any) (any, error) { return "t", nil }
	p := NewFunctionPool()
	if _, ok := p.Lookup("acme.token"); ok {
		t.Fatal("empty pool found a function")
	}
	p.Register(Contribution{
		ScriptFunctions: map[string]cp.ScriptFunc{"acme.token": fn},
	})
	if got, ok := p.Lookup("acme.token"); !ok {
		t.Error("function not found")
	} else if v, _ := got(context.Background(), nil); v != "t" {
		t.Errorf("got %v", v)
	}
}
