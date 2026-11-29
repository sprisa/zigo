// Package libc is a Zig library that uses libc, which zigo links without
// cgo. Its tests check that libc works inside a Go process.
package libc

//go:generate go run ../.. -lc libc.zig

// Available reports whether this platform can call the library.
func Available() bool { return zigoLib.Available() }
