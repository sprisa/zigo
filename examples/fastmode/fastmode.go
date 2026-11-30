// Package fastmode is the ground truth for zigo's boundedness analysis,
// which decides which functions run on the fast path. fastmode.zig names
// each function bounded_*, unbounded_* or maybe_*; the zigo command's tests
// check the analysis against those names, and this package's tests call the
// functions on the path the analysis chose.
package fastmode

//go:generate go run ../.. fastmode.zig

// Available reports whether this platform can call the library.
func Available() bool { return zigoLib.Available() }
