// Package lib is SQLite's C API, called through zigo instead of cgo. Most
// programs should use package sqlite instead.
//
// zigo.go has a Go function for each C function it supports, without the
// sqlite3_ prefix. Pointers are C pointers, and must follow SQLite's rules
// for how long they stay valid. Pass strings with a terminating zero byte.
// SQLite must not keep pointers to Go memory after a call, so pass
// SQLITE_TRANSIENT (-1) wherever it asks for a destructor.
//
// SQLite is built with SQLITE_THREADSAFE=2: use each connection and its
// statements from one goroutine at a time. Only Interrupt is safe to call
// meanwhile.
package lib

//go:generate go run -C ../.. . -o sqlite/lib -pkg lib -O ReleaseFast -export sqlite3_ -trim sqlite3_ sqlite/lib

// Available reports whether this platform can call SQLite.
func Available() bool { return zigoLib.Available() }
