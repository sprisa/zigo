//go:build linux && (amd64 || arm64)

package zig

import (
	"encoding/binary"
	"fmt"
	"os"
	"syscall"
	"unsafe"
	_ "unsafe" // for go:linkname
)

const supported = true

// Ptr converts a pointer argument for a call. Whatever p points to is moved
// to the heap if it would otherwise live on a goroutine stack, because stacks
// can move while Zig holds the address. Keep it alive with runtime.KeepAlive
// until the call returns.
func Ptr(p unsafe.Pointer) uintptr {
	return escape(p)
}

func escape(p unsafe.Pointer) uintptr

// call runs the function at offset fn from the image start with six integer
// or pointer arguments, and returns its integer or pointer result.
func (l *Library) call(fn, a0, a1, a2, a3, a4, a5 uintptr) uintptr {
	base := l.load()
	s := l.stacks.get()
	r, panicked := l.callOn(s, base+fn, a0, a1, a2, a3, a4, a5)
	if panicked != 0 {
		p := l.image.decodePanic(s.panicInfo(), base)
		l.stacks.put(s)
		panic(p)
	}
	l.stacks.put(s)
	return r
}

func (l *Library) load() uintptr {
	l.once.Do(func() {
		if l.image == nil {
			l.err = ErrUnsupported
			return
		}
		if l.err = checkThreadLocals(l.image); l.err != nil {
			return
		}
		l.mem, l.err = mapImage(l.image)
		if l.err != nil {
			return
		}
		l.base = uintptr(unsafe.Pointer(&l.mem[0]))
		l.stacks = &sharedStacks
		if l.image.LibcInit != 0 {
			l.err = l.initLibc()
		}
	})
	if l.err != nil {
		panic(l.err)
	}
	return l.base
}

// mapImage loads an image the way a dynamic loader would: copy each segment
// into fresh memory, add the load address to each absolute pointer, then
// make code executable and leave only data writable.
func mapImage(img *Image) (_ []byte, err error) {
	page := uint64(os.Getpagesize())
	size := (img.MemSize + page - 1) &^ (page - 1)
	mem, err := syscall.Mmap(-1, 0, int(size), syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE|syscall.MAP_ANON)
	if err != nil {
		return nil, fmt.Errorf("zigo: mapping the Zig library: %w", err)
	}
	defer func() {
		if err != nil {
			syscall.Munmap(mem)
		}
	}()
	if img.RelocsAt > img.SymbolsAt || uint64(img.SymbolsAt) > uint64(len(img.Data)) {
		return nil, errMalformed
	}
	for _, s := range img.Segments {
		if s.End > img.MemSize || s.Start+uint64(s.Size) > s.End || uint64(s.Data)+uint64(s.Size) > uint64(img.RelocsAt) {
			return nil, errMalformed
		}
		copy(mem[s.Start:], img.Data[s.Data:s.Data+s.Size])
	}
	base := uintptr(unsafe.Pointer(&mem[0]))
	if img.AuxvOffset >= 0 {
		if img.AuxvOffset+auxvSlots*8 > int64(img.MemSize) {
			return nil, errMalformed
		}
		for i, v := range auxv() {
			binary.LittleEndian.PutUint64(mem[img.AuxvOffset+int64(8*i):], uint64(v))
		}
	}
	relocs, err := DecodeRelocs(img.Data[img.RelocsAt:img.SymbolsAt])
	if err != nil {
		return nil, err
	}
	for _, off := range relocs {
		if uint64(off)+8 > img.MemSize {
			return nil, errMalformed
		}
		slot := mem[off : off+8]
		binary.LittleEndian.PutUint64(slot, binary.LittleEndian.Uint64(slot)+uint64(base))
	}
	for _, s := range img.Segments {
		start := s.Start &^ (page - 1)
		end := (s.End + page - 1) &^ (page - 1)
		prot := syscall.PROT_READ
		if s.Writable {
			prot |= syscall.PROT_WRITE
		}
		if s.Executable {
			prot |= syscall.PROT_EXEC
			flushICache(base+uintptr(start), base+uintptr(end))
		}
		if err := syscall.Mprotect(mem[start:end], prot); err != nil {
			return nil, fmt.Errorf("zigo: protecting the Zig library: %w", err)
		}
	}
	return mem, nil
}

// getAuxv returns the auxiliary vector the kernel gave the process, as
// (type, value) pairs. golang.org/x/sys reads it the same way.
//
//go:linkname getAuxv runtime.getAuxv
func getAuxv() []uintptr

// Auxiliary vector entries passed to Zig: plain values only. Entries that
// point into the Go binary, such as its program headers, would mislead Zig.
var auxvTypes = map[uintptr]bool{
	6:  true, // AT_PAGESZ
	16: true, // AT_HWCAP
	17: true, // AT_CLKTCK
	23: true, // AT_SECURE
	26: true, // AT_HWCAP2
	29: true, // AT_HWCAP3
	30: true, // AT_HWCAP4
	33: true, // AT_SYSINFO_EHDR: the vDSO, for clock_gettime without a system call
	51: true, // AT_MINSIGSTKSZ
}

// auxv returns the entries for zigo_auxv, ending with a zero type.
func auxv() []uintptr {
	out := []uintptr{6, uintptr(os.Getpagesize())}
	all := getAuxv()
	for i := 0; i+1 < len(all) && len(out)+2 < auxvSlots; i += 2 {
		if t := all[i]; t != 6 && auxvTypes[t] {
			out = append(out, t, all[i+1])
		}
	}
	return append(out, 0, 0)
}

func alignUp(n, align uint64) uint64 {
	if align <= 1 {
		return n
	}
	return (n + align - 1) &^ (align - 1)
}

// The hooks the Go runtime uses around its own system calls. Between them the
// scheduler and garbage collector carry on without waiting for this thread.
// gvisor links them the same way; see go.dev/issue/67401.
//
//go:linkname entersyscall runtime.entersyscall
func entersyscall()

//go:linkname exitsyscall runtime.exitsyscall
func exitsyscall()

// ccall calls a C-ABI function on the given stack. See call_linux_*.s.
func ccall(fn, a0, a1, a2, a3, a4, a5, stack uintptr) (r, panicked uintptr)

// flushICache makes newly written code visible to instruction fetch.
func flushICache(start, end uintptr)

// callInSyscall must not grow the goroutine stack between entersyscall and
// exitsyscall, hence nosplit, and Zig runs on its own stack.
//
//go:nosplit
func callInSyscall(fn, a0, a1, a2, a3, a4, a5, top uintptr) (r, panicked uintptr) {
	entersyscall()
	r, panicked = ccall(fn, a0, a1, a2, a3, a4, a5, top)
	exitsyscall()
	return r, panicked
}
