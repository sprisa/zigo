package modules

import (
	"errors"
	"runtime"
	"testing"
)

func requireZig(t *testing.T) {
	t.Helper()
	if !Available() {
		t.Skipf("zigo does not support %s/%s yet", runtime.GOOS, runtime.GOARCH)
	}
}

func TestTotal(t *testing.T) {
	requireZig(t)
	if got := Total(1, 3); got != 3600 {
		t.Errorf("Total(1, 3) = %d, want 3600", got)
	}
}

// Panics in a module have its name, and its own file and line.
func TestModulePanic(t *testing.T) {
	requireZig(t)
	defer func() {
		var p *Panic
		err, ok := recover().(error)
		if !ok || !errors.As(err, &p) || p.Message != "no such item" {
			t.Fatalf("recovered %v, want the Zig panic", err)
		}
		if len(p.Frames) == 0 || p.Frames[0].Function != "checks.inRange" ||
			p.Frames[0].File != "checks.zig" || p.Frames[0].Line != 4 {
			t.Errorf("the stack is %+v, want checks.inRange at checks.zig:4 first", p.Frames)
		}
	}()
	Total(3, 1)
}
