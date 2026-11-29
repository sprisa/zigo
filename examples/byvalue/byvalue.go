// Package byvalue calls C and Zig functions that take and return floats and
// structs by value, or that have more parameters than zigo can pass in
// registers. zigo calls these through adapters.
package byvalue

//go:generate go run ../.. .

// Available reports whether this platform can call the library.
func Available() bool { return zigoLib.Available() }
