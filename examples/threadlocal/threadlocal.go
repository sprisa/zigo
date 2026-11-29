// Package threadlocal is a zigo example whose library uses threadlocal
// variables, including through Zig's std.heap.smp_allocator.
// threadlocal.zig is the Zig source; the zigo_* files are generated.
package threadlocal

//go:generate go run ../.. threadlocal.zig

// Available reports whether this platform can call the library.
func Available() bool { return zigoLib.Available() }
