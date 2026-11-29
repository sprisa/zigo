package zigo

import (
	"encoding/binary"
	"fmt"
	"sort"
	"strings"
)

// Layout of zigo's panic record, written by the call routine (call_linux_*.s) and by
// zig/zigo.zig. It sits at the top of each Zig stack.
const (
	panicInfoSize   = 2048
	panicMessageLen = 56
	panicTraceLen   = 64
	panicTrace      = 72
	panicMessage    = 328
	panicMaxTrace   = 32
	panicMaxMessage = 1024
)

// ZigPanic is the panic value raised when Zig code panics.
//
// The Zig call is abandoned where it panicked. Memory and global state stay
// valid, but resources the call held, such as open files, are not released.
type ZigPanic struct {
	Message string
	// Frames lists the Zig functions on the stack, innermost first. Functions
	// the compiler inlined appear as the function they were inlined into.
	Frames []ZigFrame
}

// ZigFrame is a Zig function on the stack when it panicked.
type ZigFrame struct {
	Function string
	File     string
	Line     int
}

func (p *ZigPanic) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "zig: %s", p.Message)
	if len(p.Frames) > 0 {
		b.WriteString("\n\nzig stack:")
	}
	for _, f := range p.Frames {
		fmt.Fprintf(&b, "\n%s\n\t%s:%d", f.Function, f.File, f.Line)
	}
	return b.String()
}

// decodePanic reads the panic record a Zig panic left in info, for an image
// loaded at base.
func (img *Image) decodePanic(info []byte, base uintptr) *ZigPanic {
	u64 := func(off int) uint64 { return binary.LittleEndian.Uint64(info[off:]) }
	n := min(u64(panicMessageLen), panicMaxMessage)
	p := &ZigPanic{Message: string(info[panicMessage : panicMessage+n])}
	for i := range min(u64(panicTraceLen), panicMaxTrace) {
		pc := u64(panicTrace + 8*int(i))
		if pc <= uint64(base) || pc > uint64(base)+img.MemSize {
			continue // Not Zig code: the return into Go.
		}
		off := uint32(pc - uint64(base) - 1) // A return address points after its call.
		fn, ok := img.function(off)
		if !ok || isPanicMachinery(fn) {
			continue
		}
		frame := ZigFrame{Function: fn}
		if file, line, ok := img.line(off); ok {
			frame.File, frame.Line = file, line
		}
		p.Frames = append(p.Frames, frame)
	}
	return p
}

// isPanicMachinery reports whether fn is part of zigo's or Zig's panic
// handling, which would otherwise top every trace.
func isPanicMachinery(fn string) bool {
	return strings.HasPrefix(fn, "zigo.") || strings.HasPrefix(fn, "debug.")
}

func (img *Image) function(off uint32) (string, bool) {
	i := sort.Search(len(img.FuncStart), func(i int) bool { return img.FuncStart[i] > off })
	if i == 0 || off >= img.FuncEnd[i-1] {
		return "", false
	}
	return img.FuncName[i-1], true
}

func (img *Image) line(off uint32) (file string, line int, ok bool) {
	n := len(img.Lines) / 3
	i := sort.Search(n, func(i int) bool { return img.Lines[3*i] > off })
	if i == 0 {
		return "", 0, false
	}
	fi := img.Lines[3*(i-1)+1]
	if int(fi) >= len(img.Files) {
		return "", 0, false
	}
	return img.Files[fi], int(img.Lines[3*(i-1)+2]), true
}
