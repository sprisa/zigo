//go:build linux && (amd64 || arm64) && !zigo_no_threadlocals

package zig

import (
	"encoding/binary"
	"fmt"
)

// callOn runs the function at address fn on stack s.
func (l *Library) callOn(s *stack, fn, a0, a1, a2, a3, a4, a5 uintptr) (r, panicked uintptr) {
	if tl := l.image.ThreadLocals; tl != nil {
		return callInSyscallThreadLocals(fn, a0, a1, a2, a3, a4, a5, s.top, s.prepareThreadLocals(tl, l.mem))
	}
	return callInSyscall(fn, a0, a1, a2, a3, a4, a5, s.top)
}

// canFastCall reports whether fast calls into the library work. Otherwise
// they take the regular path.
func (l *Library) canFastCall() bool { return l.image.ThreadLocals == nil || fastThreadLocals() }

// fastCallOn is callOn for fast calls.
func (l *Library) fastCallOn(s *stack, fn, a0, a1, a2, a3, a4, a5 uintptr) (r, panicked uintptr) {
	if tl := l.image.ThreadLocals; tl != nil {
		return ccallThreadLocalsUnblockedArch(fn, a0, a1, a2, a3, a4, a5, s.top, s.prepareThreadLocals(tl, l.mem))
	}
	return ccall(fn, a0, a1, a2, a3, a4, a5, s.top)
}

// checkThreadLocals reports a problem with an image's threadlocal variables.
func checkThreadLocals(img *Image) error {
	tl := img.ThreadLocals
	if tl == nil {
		return nil
	}
	if tl.Start+tl.FileSize > img.MemSize || tl.FileSize > tl.MemSize {
		return errMalformed
	}
	if size := threadLocalsSize(tl); size > threadLocalsReserve {
		return fmt.Errorf("zigo: the Zig library's threadlocal variables need %d bytes; zigo supports up to %d",
			size, threadLocalsReserve)
	}
	return nil
}

// prepareThreadLocals sets up a fresh block of threadlocal variables for one
// call in the stack's thread-locals area, and returns the thread pointer for
// it. Each call gets the variables' initial values: threadlocal values do not
// outlast a call.
func (s *stack) prepareThreadLocals(tl *ThreadLocals, image []byte) uintptr {
	tp, data := threadLocalsLayout(tl, s.end)
	block := s.bytes(data, uintptr(tl.MemSize))
	n := copy(block, image[tl.Start:tl.Start+tl.FileSize])
	clear(block[n:])
	if threadPointerToItself {
		// x86-64 reads the thread pointer itself from offset 0.
		binary.LittleEndian.PutUint64(s.bytes(tp, 8), uint64(tp))
	}
	return tp
}

// ccallThreadLocals is ccall with the thread pointer set to tp and signals
// blocked for the duration of the call. ccallThreadLocalsArch picks it, or a
// variant that leaves signals alone where that is safe.
func ccallThreadLocals(fn, a0, a1, a2, a3, a4, a5, stack, tp uintptr) (r, panicked uintptr)

//go:nosplit
func callInSyscallThreadLocals(fn, a0, a1, a2, a3, a4, a5, top, tp uintptr) (r, panicked uintptr) {
	entersyscall()
	r, panicked = ccallThreadLocalsArch(fn, a0, a1, a2, a3, a4, a5, top, tp)
	exitsyscall()
	return r, panicked
}
