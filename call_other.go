//go:build !(linux && (amd64 || arm64))

package zigo

import "unsafe"

const supported = false

// Ptr converts a pointer argument for Call.
func Ptr(p unsafe.Pointer) uintptr {
	return uintptr(p)
}

// Call panics with ErrUnsupported: zigo does not support this platform yet.
func (l *Library) Call(fn, a0, a1, a2, a3, a4, a5 uintptr) uintptr {
	panic(ErrUnsupported)
}
