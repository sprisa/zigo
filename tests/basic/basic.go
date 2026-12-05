// Package basic tests exported functions with every supported parameter type,
// globals, vtables, panics and system calls. basic.zig is the Zig source; the
// zigo_* files are generated.
package basic

//go:generate go run ../.. -fast add_fast,lookup_fast basic.zig

// Available reports whether this platform can call the library.
func Available() bool { return zigoLib.Available() }
