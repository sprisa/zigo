//go:build !zigo_no_threadlocals

package zig

import _ "unsafe" // for go:linkname

// AArch64 lays thread-locals out as variant I of the ELF thread-local storage
// ABI: the thread pointer points at a 16-byte control block, and the
// variables follow it, aligned.
const threadPointerToItself = false

// threadLocalsLayout places a thread-locals block in the 16-byte aligned area
// ending at end, and returns the thread pointer and where the variables
// start.
func threadLocalsLayout(tl *ThreadLocals, end uintptr) (tp, data uintptr) {
	area := uint64(end - threadLocalsReserve)
	tp = uintptr(alignUp(area, max(tl.Align, 16)))
	return tp, tp + uintptr(alignUp(16, tl.Align))
}

// threadLocalsSize is the room a thread-locals block needs, including
// alignment.
func threadLocalsSize(tl *ThreadLocals) uint64 {
	return max(tl.Align, 16) + alignUp(16, tl.Align) + tl.MemSize
}

// iscgo reports whether the program links runtime/cgo. Only then does Go
// keep the current goroutine in TPIDR_EL0, where a signal handler running
// during a Zig call would find Zig's thread pointer instead.
//
//go:linkname iscgo runtime.iscgo
var iscgo bool

func ccallThreadLocalsUnblocked(fn, a0, a1, a2, a3, a4, a5, stack, tp uintptr) (r, panicked uintptr)

//go:nosplit
func ccallThreadLocalsArch(fn, a0, a1, a2, a3, a4, a5, stack, tp uintptr) (r, panicked uintptr) {
	if !iscgo {
		return ccallThreadLocalsUnblocked(fn, a0, a1, a2, a3, a4, a5, stack, tp)
	}
	return ccallThreadLocals(fn, a0, a1, a2, a3, a4, a5, stack, tp)
}

// fastThreadLocals reports whether fast calls can swap the thread pointer
// without blocking signals.
func fastThreadLocals() bool { return !iscgo }

// ccallThreadLocalsUnblockedArch is like ccallArgs.
//
//go:nosplit
//go:norace
func ccallThreadLocalsUnblockedArch(fn uintptr, a *callArgs, stack, tp uintptr) (r, panicked uintptr) {
	return ccallThreadLocalsUnblocked(fn, a[0], a[1], a[2], a[3], a[4], a[5], stack, tp)
}
