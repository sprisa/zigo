// Package modules is a zigo example whose library imports Zig modules from
// its build.zig. lib/inventory.zig is the Zig source; zigo.go and __zigo__
// are generated.
package modules

//go:generate go run ../.. lib/inventory.zig

// Available reports whether this platform can call the library.
func Available() bool { return zigoLib.Available() }
