// Package portable is a Zig library whose stacks are 8 MiB, not the default
// 1 MiB, and that links libc. Its tests check that zigo libraries with
// different runtimes work together in one program.
package portable

//go:generate go run ../.. -stack 8M portable.zig

// Available reports whether this platform can call the library.
func Available() bool { return zigoLib.Available() }
