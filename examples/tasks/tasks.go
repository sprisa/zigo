// Package tasks is a zigo example of Zig's tasks, which functions with a
// std.Io can start. Each has its own goroutine. tasks.zig is the Zig source;
// zigo.go and __zigo__ are generated. There is no other Go code.
package tasks

//go:generate go run ../.. tasks.zig
