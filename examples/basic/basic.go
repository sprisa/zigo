// Package basic is a zigo example that uses every supported parameter
// type, globals, vtables, panics and system calls. It is also the subject of
// zigo's tests. basic.zig is the Zig source; the zigo_* files are generated.
package basic

//go:generate go run ../.. -fast add_fast,lookup_fast basic.zig

// Available reports whether this platform can call the library.
func Available() bool { return zigoLib.Available() }
