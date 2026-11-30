//go:build linux && (amd64 || arm64) && zigo_no_libc

package zig

// The library has no libc: see libc_linux.go for those that do.

type libcState struct{}

func (l *Library) initLibc() error { return errMalformed }
