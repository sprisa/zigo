//go:build (amd64 || arm64) && zigo_no_threadlocals

package zig

// The library has no threadlocal variables, so there are none to prepare.
func prepareThreadLocalVars(*ThreadLocals, []byte) error { return errMalformed }
