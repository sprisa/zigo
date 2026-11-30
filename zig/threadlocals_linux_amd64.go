//go:build !zigo_no_threadlocals

package zig

// x86-64 lays thread-locals out as variant II of the ELF thread-local storage
// ABI: the variables sit just below the thread pointer, which points at a
// control block whose first word is the thread pointer itself.
const threadPointerToItself = true

// threadLocalsLayout places a thread-locals block in the area ending at end,
// and returns the thread pointer and where the variables start.
func threadLocalsLayout(tl *ThreadLocals, end uintptr) (tp, data uintptr) {
	align := max(tl.Align, 16)
	tp = uintptr(uint64(end-8) &^ (align - 1))
	return tp, tp - uintptr(alignUp(tl.MemSize, tl.Align))
}

// threadLocalsSize is the room a thread-locals block needs, including
// alignment.
func threadLocalsSize(tl *ThreadLocals) uint64 {
	return alignUp(tl.MemSize, tl.Align) + max(tl.Align, 16) + 8
}

// ccallThreadLocalsArch calls ccallThreadLocals: on amd64 Go always keeps the
// current goroutine behind the thread pointer, so signals stay blocked.
//
//go:nosplit
func ccallThreadLocalsArch(fn, a0, a1, a2, a3, a4, a5, stack, tp uintptr) (r, panicked uintptr) {
	return ccallThreadLocals(fn, a0, a1, a2, a3, a4, a5, stack, tp)
}

// fastThreadLocals reports whether fast calls can swap the thread pointer
// without blocking signals: never on amd64, so fast calls into libraries with
// threadlocal variables take the regular path.
func fastThreadLocals() bool { return false }

func ccallThreadLocalsUnblockedArch(fn, a0, a1, a2, a3, a4, a5, stack, tp uintptr) (r, panicked uintptr) {
	panic("unreachable")
}
