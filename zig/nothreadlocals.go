//go:build (linux || darwin) && (amd64 || arm64) && zigo_no_threadlocals

package zig

// The library has no threadlocal variables: see threadlocals_linux.go for
// what calls do for those that have them.

func (l *Library) callOn(s *stack, fn, a0, a1, a2, a3, a4, a5 uintptr) (r, panicked uintptr) {
	return callInSyscall(fn, a0, a1, a2, a3, a4, a5, s.top)
}

func (l *Library) canFastCall() bool { return true }

func (l *Library) fastCallOn(s *stack, fn, a0, a1, a2, a3, a4, a5 uintptr) (r, panicked uintptr) {
	return ccall(fn, a0, a1, a2, a3, a4, a5, s.top)
}

func checkThreadLocals(img *Image) error {
	if img.ThreadLocals != nil {
		return errMalformed
	}
	return nil
}
