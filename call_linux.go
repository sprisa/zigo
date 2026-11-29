//go:build linux && (amd64 || arm64)

package zigo

import (
	"encoding/binary"
	"fmt"
	"os"
	"sync"
	"syscall"
	"unsafe"
	_ "unsafe" // for go:linkname
)

const supported = true

// Ptr converts a pointer argument for Call. Whatever p points to is moved to
// the heap if it would otherwise live on a goroutine stack, because stacks
// can move while Zig holds the address. Keep it alive with runtime.KeepAlive
// until Call returns.
func Ptr(p unsafe.Pointer) uintptr {
	return escape(p)
}

func escape(p unsafe.Pointer) uintptr

// Call runs the function at offset fn from the image start with up to six
// integer or pointer arguments, and returns its integer or pointer result.
// Generated wrappers call it; arguments that point into Go memory must be
// kept alive by the caller until Call returns.
//
// A Zig panic panics with a *ZigPanic.
func (l *Library) Call(fn, a0, a1, a2, a3, a4, a5 uintptr) uintptr {
	base := l.load()
	s := getStack()
	r, panicked := callInSyscall(base+fn, a0, a1, a2, a3, a4, a5, s.top)
	if panicked != 0 {
		p := l.image.decodePanic(s.panicInfo(), base)
		putStack(s)
		panic(p)
	}
	putStack(s)
	return r
}

func (l *Library) load() uintptr {
	l.once.Do(func() {
		if l.image == nil {
			l.err = ErrUnsupported
			return
		}
		l.base, l.err = mapImage(l.image)
	})
	if l.err != nil {
		panic(l.err)
	}
	return l.base
}

// mapImage loads an image the way a dynamic loader would: copy each segment
// into fresh memory, add the load address to each absolute pointer, then
// make code executable and leave only data writable.
func mapImage(img *Image) (_ uintptr, err error) {
	page := uint64(os.Getpagesize())
	size := (img.MemSize + page - 1) &^ (page - 1)
	mem, err := syscall.Mmap(-1, 0, int(size), syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE|syscall.MAP_ANON)
	if err != nil {
		return 0, fmt.Errorf("zigo: mapping the Zig library: %w", err)
	}
	defer func() {
		if err != nil {
			syscall.Munmap(mem)
		}
	}()
	for _, s := range img.Segments {
		if s.End > img.MemSize || s.Start+uint64(s.Size) > s.End || uint64(s.Data)+uint64(s.Size) > uint64(len(img.Data)) {
			return 0, fmt.Errorf("zigo: malformed Zig library image")
		}
		copy(mem[s.Start:], img.Data[s.Data:s.Data+s.Size])
	}
	base := uintptr(unsafe.Pointer(&mem[0]))
	if img.PageSizeOffset >= 0 {
		if img.PageSizeOffset+8 > int64(img.MemSize) {
			return 0, fmt.Errorf("zigo: malformed Zig library image")
		}
		binary.LittleEndian.PutUint64(mem[img.PageSizeOffset:], page)
	}
	for _, off := range img.Relocs {
		if uint64(off)+8 > img.MemSize {
			return 0, fmt.Errorf("zigo: malformed Zig library image")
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
			return 0, fmt.Errorf("zigo: protecting the Zig library: %w", err)
		}
	}
	return base, nil
}

// Zig code runs on stacks mapped outside Go's heap, each with an unmapped
// guard region below it, so an overflow faults instead of overwriting
// memory. They are kept on a free list, not a sync.Pool, which would drop
// them at garbage collection without unmapping them.
const (
	stackSize = 1 << 20
	guardSize = 64 << 10 // Covers 4, 16 and 64 KiB pages.
)

type stack struct {
	mem []byte
	top uintptr
}

var (
	stacksMu sync.Mutex
	stacks   []*stack
)

func getStack() *stack {
	stacksMu.Lock()
	if n := len(stacks); n > 0 {
		s := stacks[n-1]
		stacks = stacks[:n-1]
		stacksMu.Unlock()
		return s
	}
	stacksMu.Unlock()
	mem, err := syscall.Mmap(-1, 0, guardSize+stackSize, syscall.PROT_NONE, syscall.MAP_PRIVATE|syscall.MAP_ANON)
	if err != nil {
		panic(fmt.Sprintf("zigo: mapping a Zig stack: %v", err))
	}
	if err := syscall.Mprotect(mem[guardSize:], syscall.PROT_READ|syscall.PROT_WRITE); err != nil {
		panic(fmt.Sprintf("zigo: mapping a Zig stack: %v", err))
	}
	return &stack{mem: mem, top: (uintptr(unsafe.Pointer(&mem[0])) + uintptr(len(mem))) &^ 15}
}

func putStack(s *stack) {
	stacksMu.Lock()
	stacks = append(stacks, s)
	stacksMu.Unlock()
}

// panicInfo returns the panic record at the top of the stack.
func (s *stack) panicInfo() []byte {
	start := s.top - panicInfoSize - uintptr(unsafe.Pointer(&s.mem[0]))
	return s.mem[start : start+panicInfoSize]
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
