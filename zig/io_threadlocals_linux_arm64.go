//go:build !zigo_no_io && !zigo_no_threadlocals

package zig

import (
	"syscall"
	"unsafe"
)

// ioThread has what the thread needs each time that a call starts or
// continues, as either can be on another thread: the thread pointer for the
// library's threadlocal variables, or 0 if it has none. threadlocals_linux.go
// has more about these.
type ioThread struct {
	tp uintptr
}

func (l *Library) ioThread(s *stack) ioThread {
	if tl := l.image.ThreadLocals; tl != nil {
		return ioThread{s.prepareThreadLocals(tl, l.mem)}
	}
	return ioThread{}
}

func (t ioThread) start(fn uintptr, a *[6]uintptr, top uintptr) (r, status uintptr) {
	if t.tp == 0 {
		return startInSyscall(fn, a[0], a[1], a[2], a[3], a[4], a[5], top)
	}
	return startThreadLocals(fn, a[0], a[1], a[2], a[3], a[4], a[5], top, t.tp)
}

func (t ioThread) resume(reply, top uintptr) (r, status uintptr) {
	if t.tp == 0 {
		return resumeInSyscall(reply, top)
	}
	return resumeThreadLocals(reply, top, t.tp)
}

// swapThreadPointer sets the thread pointer, TPIDR_EL0, and returns the one
// before. Go's own code does not use it, so this can call Zig from Go: Go's
// registers have the goroutine. If the program uses cgo, signal handlers get
// the goroutine from it, so signals must be blocked.
func swapThreadPointer(tp uintptr) uintptr

// swapSignals blocks the signals in mask, and no others, and returns those
// that were blocked before.
//
//go:nosplit
//go:norace
func swapSignals(mask uint64) (old uint64) {
	const setMask = 2
	syscall.RawSyscall6(syscall.SYS_RT_SIGPROCMASK, setMask, uintptr(unsafe.Pointer(&mask)), uintptr(unsafe.Pointer(&old)), 8, 0, 0)
	return old
}

//go:nosplit
//go:norace
func startThreadLocals(fn, a0, a1, a2, a3, a4, a5, top, tp uintptr) (r, status uintptr) {
	entersyscall()
	if iscgo {
		signals := swapSignals(^uint64(0))
		old := swapThreadPointer(tp)
		r, status = ccallIO(fn, a0, a1, a2, a3, a4, a5, top)
		swapThreadPointer(old)
		swapSignals(signals)
	} else {
		old := swapThreadPointer(tp)
		r, status = ccallIO(fn, a0, a1, a2, a3, a4, a5, top)
		swapThreadPointer(old)
	}
	exitsyscall()
	return r, status
}

//go:nosplit
//go:norace
func resumeThreadLocals(reply, top, tp uintptr) (r, status uintptr) {
	entersyscall()
	if iscgo {
		signals := swapSignals(^uint64(0))
		old := swapThreadPointer(tp)
		r, status = cresume(reply, 0, 0, 0, 0, 0, 0, top)
		swapThreadPointer(old)
		swapSignals(signals)
	} else {
		old := swapThreadPointer(tp)
		r, status = cresume(reply, 0, 0, 0, 0, 0, 0, top)
		swapThreadPointer(old)
	}
	exitsyscall()
	return r, status
}
