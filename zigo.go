// Package zigo calls Zig code from Go without cgo.
//
// The zigo command builds a Zig library into a memory image for each
// supported platform and generates Go wrappers for its exported functions.
// This package loads that image at run time and calls into it: Zig runs on its
// own stack, the Go scheduler and garbage collector carry on during the call,
// and a Zig panic becomes a Go panic carrying a *ZigPanic.
//
// Programs stay a single static binary built with CGO_ENABLED=0.
//
// Supported platforms: linux/amd64 and linux/arm64. Elsewhere the generated
// wrappers compile, Library.Available reports false, and calls panic with
// ErrUnsupported.
package zigo

import (
	"fmt"
	"runtime"
	"sync"
)

// ErrUnsupported is the panic value of a call on a platform zigo does not
// support yet.
var ErrUnsupported = fmt.Errorf("zigo: Zig libraries are not supported on %s/%s yet", runtime.GOOS, runtime.GOARCH)

// Image describes a Zig library built by the zigo command for one platform.
// Generated code fills it in; its layout may change between zigo versions.
type Image struct {
	// Data holds the contents of each segment's file-backed part, in order.
	Data string
	// MemSize is the size of the library in memory.
	MemSize uint64
	// Segments lists the library's memory ranges and their permissions.
	Segments []Segment
	// Relocs lists offsets of absolute pointers. Each holds an offset from the
	// image start, and the loader adds the load address.
	Relocs []uint32
	// PageSizeOffset is where the loader writes the page size for Zig's
	// getauxval, or -1.
	PageSizeOffset int64

	// Function and line tables, for Zig panics. Functions are sorted by start
	// offset; Lines holds (offset, file index, line) triples sorted by offset.
	FuncStart []uint32
	FuncEnd   []uint32
	FuncName  []string
	Files     []string
	Lines     []uint32
}

// Segment is a memory range of an Image.
type Segment struct {
	Start, End uint64 // Offsets from the image start.
	Data, Size uint32 // The file-backed part, in Image.Data; the rest is zero.
	Writable   bool
	Executable bool
}

// Library is a Zig library, loaded on its first call.
type Library struct {
	image *Image
	once  sync.Once
	base  uintptr
	err   error
}

// New returns a Library for image. A nil image means the platform is not
// supported.
func New(image *Image) *Library {
	return &Library{image: image}
}

// Available reports whether the library can be called on this platform.
func (l *Library) Available() bool {
	return supported && l.image != nil
}

// Bool converts a Go bool to a Zig bool argument.
func Bool(b bool) uintptr {
	if b {
		return 1
	}
	return 0
}
