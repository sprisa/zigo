package shared

import (
	"errors"
	"runtime"
	"sync"
	"testing"

	"github.com/sprisa/zigo/examples/shared/first"
	"github.com/sprisa/zigo/examples/shared/second"
)

// The libraries' panics have one type, from their runtime.
var _ *first.Panic = (*second.Panic)(nil)

func requireZig(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" || runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		t.Skipf("zigo does not support %s/%s yet", runtime.GOOS, runtime.GOARCH)
	}
}

func TestBoth(t *testing.T) {
	requireZig(t)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for i := range 1000 {
				if got, err := first.Divide(int64(i)*6, 3); got != int64(i)*2 || err != nil {
					t.Errorf("Divide(%d, 3) = %d, %v", i*6, got, err)
					return
				}
				if got, err := second.Repeat("ab", uint(i%4)); err != nil || len(got) != 2*(i%4) {
					t.Errorf("Repeat(ab, %d) = %q, %v", i%4, got, err)
					return
				}
			}
		})
	}
	wg.Wait()
	if _, err := first.Divide(1, 0); !errors.Is(err, first.ErrDivisionByZero) {
		t.Errorf("Divide(1, 0) returned %v, want ErrDivisionByZero", err)
	}
	if span, ok := second.Find("hello there", "the"); !ok || span != (second.Span{Start: 6, Len: 3}) {
		t.Errorf("Find = %+v, %v", span, ok)
	}
}

// A panic in one library is the type that the other's Panic is too.
func TestPanic(t *testing.T) {
	requireZig(t)
	defer func() {
		var p *second.Panic
		if err, _ := recover().(error); !errors.As(err, &p) || p.ZigoPanic() != "index out of bounds: index 3, len 2" {
			t.Errorf("recovered %v, want a panic for the index", err)
		}
	}()
	first.Item([]uint32{1, 2}, 3)
}
