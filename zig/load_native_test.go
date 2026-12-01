//go:build (linux || darwin) && (amd64 || arm64)

package zig

import (
	"errors"
	"sync"
	"testing"
)

// A library that cannot be loaded must never seem to be, however many times
// it is called.
func TestLoadFails(t *testing.T) {
	for name, c := range map[string]struct {
		image *Image
		want  error
	}{
		"no image":        {nil, ErrUnsupported},
		"malformed image": {&Image{MemSize: 1 << 16, RelocsAt: 5}, errMalformed},
	} {
		l := New(c.image)
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				for _, call := range []func() uintptr{l.load, func() uintptr { return l.Call0(8) }, func() uintptr { return l.Fast0(8) }} {
					func() {
						defer func() {
							if err, _ := recover().(error); !errors.Is(err, c.want) {
								t.Errorf("%s: it panicked with %v, want %v", name, err, c.want)
							}
						}()
						call()
						t.Errorf("%s: it did not panic", name)
					}()
				}
			})
		}
		wg.Wait()
		if l.loaded.Load() != 0 {
			t.Errorf("%s: it seems to be loaded", name)
		}
	}
}
