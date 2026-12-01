//go:build (linux || darwin) && (amd64 || arm64) && zigo_no_threadlocals

package zig

// The library has no threadlocal variables: see threadlocals_linux.go for
// what calls do for those that have them.

func (l *Library) callOn(s *stack, fn uintptr, a *callArgs) (r, panicked uintptr) {
	return callInSyscall(fn, a, s.top)
}

func (l *Library) canFastCall() bool { return true }

func (l *Library) fastCallOn(s *stack, fn uintptr, a *callArgs) (r, panicked uintptr) {
	return ccallArgs(fn, a, s.top)
}

func checkThreadLocals(img *Image) error {
	if img.ThreadLocals != nil {
		return errMalformed
	}
	return nil
}
