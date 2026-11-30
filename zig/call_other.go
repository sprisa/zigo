//go:build !((linux || darwin) && (amd64 || arm64))

package zig

import "unsafe"

const supported = false

// Ptr converts a pointer argument for a call.
func Ptr(p unsafe.Pointer) uintptr {
	return uintptr(p)
}

func (l *Library) call(fn, a0, a1, a2, a3, a4, a5 uintptr) uintptr {
	panic(ErrUnsupported)
}

func (l *Library) fastCall(fn, a0, a1, a2, a3, a4, a5 uintptr) uintptr {
	panic(ErrUnsupported)
}

// platform is the state a Library needs to make calls: none here.
type platform struct{}
