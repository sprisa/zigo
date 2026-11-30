//go:build (darwin && (amd64 || arm64)) || (linux && (amd64 || arm64) && zigo_no_libc)

package zig

// The library has no libc of its own: see libc_linux.go for those that do.
// On macOS, they all use libSystem.

type libcState struct{}

func (l *Library) initLibc() error { return errMalformed }
