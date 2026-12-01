//go:build (linux || darwin) && (amd64 || arm64) && !zigo_no_io && !(darwin && !zigo_no_threadlocals) && !(linux && arm64 && !zigo_no_threadlocals)

package zig

func (l *Library) prepareIO(*stack) {}
