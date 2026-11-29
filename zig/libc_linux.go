//go:build linux && (amd64 || arm64) && !zigo_no_libc

package zig

import (
	"os"
	"syscall"
	"unsafe"
)

// libcState is what the library's libc keeps pointers to: the environment
// and auxiliary vector it was set up with.
type libcState struct {
	env  []*byte
	auxv []uintptr
}

// initLibc sets up the library's libc, and gives the library its own stacks,
// each holding that libc's per-thread data. See libc/init.c.
func (l *Library) initLibc() error {
	threadInit := l.base + uintptr(l.image.ThreadInit)
	l.stacks = &stackPool{setup: func(s *stack) {
		callInSyscall(threadInit, uintptr(s.id), 0, 0, 0, 0, 0, s.top)
	}}
	for _, kv := range os.Environ() {
		if p, err := syscall.BytePtrFromString(kv); err == nil {
			l.env = append(l.env, p)
		}
	}
	l.env = append(l.env, nil)
	l.auxv = auxv()
	s := l.stacks.get()
	defer l.stacks.put(s)
	// This also runs the library's constructors, which can panic.
	_, panicked := callInSyscall(l.base+uintptr(l.image.LibcInit),
		escape(unsafe.Pointer(&l.auxv[0])), escape(unsafe.Pointer(&l.env[0])), 0, 0, 0, 0, s.top)
	if panicked != 0 {
		return l.image.decodePanic(s.panicInfo(), l.base)
	}
	return nil
}
