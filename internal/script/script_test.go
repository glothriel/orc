package script

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dop251/goja"
)

func run(t *testing.T, s *Script, timeout time.Duration, vals map[string]any) (any, error) {
	t.Helper()
	return s.Run(context.Background(), timeout, func(rt *goja.Runtime) error {
		for k, v := range vals {
			if err := rt.Set(k, v); err != nil {
				return err
			}
		}
		return nil
	})
}

func TestParams(t *testing.T) {
	s, err := Compile("p", []string{"a", "b"}, "return {sum: a + b};")
	if err != nil {
		t.Fatal(err)
	}
	got, err := run(t, s, time.Second, map[string]any{"a": 1, "b": 2})
	if err != nil {
		t.Fatal(err)
	}
	if m, _ := got.(map[string]any); m["sum"] != int64(3) {
		t.Fatalf("got %#v", got)
	}
}

func TestCompileError(t *testing.T) {
	_, err := Compile("bad", nil, "return (;")
	if !errors.Is(err, ErrCompile) {
		t.Fatalf("got %v", err)
	}
}

func TestThrown(t *testing.T) {
	s, _ := Compile("thrower", nil, `throw new Error("boom");`)
	_, err := run(t, s, time.Second, nil)
	if !errors.Is(err, ErrThrown) || errors.Is(err, ErrTimeout) || errors.Is(err, ErrCompile) {
		t.Fatalf("got %v", err)
	}
}

func TestTimeout(t *testing.T) {
	s, _ := Compile("loop", nil, `while (true) {}`)
	_, err := run(t, s, 50*time.Millisecond, nil)
	if !errors.Is(err, ErrTimeout) || errors.Is(err, ErrThrown) {
		t.Fatalf("got %v", err)
	}
	// The runtime is usable again.
	s2, _ := Compile("ok", nil, `return 1;`)
	if _, err := run(t, s2, time.Second, nil); err != nil {
		t.Fatal(err)
	}
}

func TestSlowHelperDoesNotTrip(t *testing.T) {
	s, _ := Compile("slow", nil, `slow(); return 1;`)
	h := s.Helper(func(goja.FunctionCall) goja.Value {
		time.Sleep(200 * time.Millisecond)
		return goja.Undefined()
	})
	got, err := run(t, s, 50*time.Millisecond, map[string]any{"slow": h})
	if err != nil || got != int64(1) {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestTimeAfterHelperIsBounded(t *testing.T) {
	s, _ := Compile("after", nil, `slow(); while (true) {}`)
	h := s.Helper(func(goja.FunctionCall) goja.Value {
		time.Sleep(100 * time.Millisecond)
		return goja.Undefined()
	})
	_, err := run(t, s, 50*time.Millisecond, map[string]any{"slow": h})
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("got %v", err)
	}
}

func TestContextCancel(t *testing.T) {
	s, _ := Compile("loop", nil, `while (true) {}`)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(30*time.Millisecond, cancel)
	_, err := s.Run(ctx, time.Minute, nil)
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrTimeout) {
		t.Fatalf("got %v", err)
	}
}

func TestBtoa(t *testing.T) {
	s, _ := Compile("b", nil, `return btoa("x-access-token:abc");`)
	got, err := run(t, s, time.Second, nil)
	if err != nil || got != "eC1hY2Nlc3MtdG9rZW46YWJj" {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestDeniedGlobals(t *testing.T) {
	for _, body := range []string{`return eval("1");`, `return Date.now();`, `return Math.random();`} {
		s, err := Compile("d", nil, body)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := run(t, s, time.Second, nil); !errors.Is(err, ErrThrown) {
			t.Errorf("%s: got %v", body, err)
		}
	}
}

func TestStrictAndDeniedConstructors(t *testing.T) {
	try := func(body string) error {
		sc, err := Compile("t", nil, body)
		if err != nil {
			t.Fatal(err)
		}
		_, err = sc.Run(context.Background(), time.Second, nil)
		return err
	}
	for _, body := range []string{
		`leaked = 1`, `new Date()`, `Date()`, `Function("return 1")()`, `(function(){}).constructor("return 1")()`,
	} {
		if err := try(body); !errors.Is(err, ErrThrown) {
			t.Errorf("%s: want ErrThrown, got %v", body, err)
		}
	}
	if err := try(`return new Date("2026-01-01T00:00:00Z").getTime() + Date.parse("2026-01-01T00:00:00Z")`); err != nil {
		t.Error(err)
	}
}
