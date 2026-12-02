//go:build (linux || darwin) && (amd64 || arm64)

package zig

import (
	"errors"
	"os"
	"runtime/debug"
	"sync"
	"syscall"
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

// Segments in parts get their data, and each keeps its own permissions, even
// where one ends as the next starts.
func TestLoadParts(t *testing.T) {
	page := uint64(os.Getpagesize())
	l := New(&Image{
		Data:     "\x01\x02\x03\x00\x00",
		RelocsAt: 3, ImportsAt: 4, SymbolsAt: 5,
		MemSize:    4 * page,
		AuxvOffset: -1,
		Segments: []Segment{
			{Start: 0, End: page, Data: 0, Size: 1},
			{Start: page, End: 2 * page, Data: 1, Size: 1},
			{Start: 2 * page, End: 3 * page, Data: 2, Size: 1, Writable: true},
			{Start: 3 * page, End: 4 * page, Data: 3, Size: 0, Writable: true},
		},
	})
	mem, err := l.mapImage()
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Munmap(mem)
	for i, want := range []byte{1, 2, 3, 0} {
		if got := mem[uint64(i)*page]; got != want {
			t.Errorf("page %d starts with %d, want %d", i, got, want)
		}
	}
	defer debug.SetPanicOnFault(debug.SetPanicOnFault(true))
	for i, writable := range []bool{false, false, true, true} {
		func() {
			defer func() {
				if faulted := recover() != nil; faulted == writable {
					t.Errorf("page %d: writing to it faulted: %v, want %v", i, faulted, !writable)
				}
			}()
			mem[uint64(i)*page+8] = 1
		}()
	}
}
