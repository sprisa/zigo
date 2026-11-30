//go:build (amd64 || arm64) && !zigo_no_threadlocals

package zig

import (
	"encoding/binary"
	"fmt"
)

// On macOS, code finds a threadlocal variable by calling the function in a
// description of it, which dyld would set. zigo sets its own, which finds the
// variables in the stack's thread-locals area, from the stack pointer. So
// calls leave the thread pointer and signals alone, and libSystem keeps using
// the thread's own variables.

// threadLocalsAt is where the thread-locals area is in a stack's slot.
const threadLocalsAt = slotSize - libcReserve - threadLocalsReserve

// threadLocalAddress is called by Zig, with the address of a description. It
// returns the variable's address, and preserves almost every register.
func threadLocalAddress()

// threadLocalAddressPC returns its address. Go's own function values are for
// another calling convention.
func threadLocalAddressPC() uintptr

// blockAt returns where the block of variables is in a stack's slot.
func (tl *ThreadLocals) blockAt() uint64 { return alignUp(threadLocalsAt, tl.Align) }

// prepareThreadLocalVars sets each variable's function, and makes its offset
// in the block its offset in the stack's slot.
func prepareThreadLocalVars(tl *ThreadLocals, mem []byte) error {
	const size = 24 // The function, a key that only dyld uses, and the offset.
	if tl.Vars > uint64(len(mem)) || tl.VarsCount > (uint64(len(mem))-tl.Vars)/size {
		return errMalformed
	}
	for i := range tl.VarsCount {
		v := mem[tl.Vars+size*i:][:size]
		offset := binary.LittleEndian.Uint64(v[16:])
		if offset == ^uint64(0) {
			continue // zigo left it out. With no function, using it crashes.
		}
		if offset > tl.MemSize {
			return errMalformed
		}
		binary.LittleEndian.PutUint64(v, uint64(threadLocalAddressPC()))
		binary.LittleEndian.PutUint64(v[16:], offset+tl.blockAt())
	}
	return nil
}

// callOn runs the function at address fn on stack s.
func (l *Library) callOn(s *stack, fn, a0, a1, a2, a3, a4, a5 uintptr) (r, panicked uintptr) {
	s.prepareThreadLocals(l)
	return callInSyscall(fn, a0, a1, a2, a3, a4, a5, s.top)
}

// canFastCall reports whether fast calls into the library work.
func (l *Library) canFastCall() bool { return true }

// fastCallOn is callOn for fast calls.
func (l *Library) fastCallOn(s *stack, fn, a0, a1, a2, a3, a4, a5 uintptr) (r, panicked uintptr) {
	s.prepareThreadLocals(l)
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
	if size := tl.blockAt() - threadLocalsAt + tl.MemSize; size > threadLocalsReserve {
		return fmt.Errorf("zigo: the Zig library's threadlocal variables need %d bytes; zigo supports up to %d",
			size, threadLocalsReserve)
	}
	return nil
}

// prepareThreadLocals gives threadlocal variables their initial values.
// Their values do not outlast a call.
func (s *stack) prepareThreadLocals(l *Library) {
	tl := l.image.ThreadLocals
	if tl == nil {
		return
	}
	block := s.mem[tl.blockAt():][:tl.MemSize]
	n := copy(block, l.mem[tl.Start:tl.Start+tl.FileSize])
	clear(block[n:])
}
