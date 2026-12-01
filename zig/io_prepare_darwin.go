//go:build (amd64 || arm64) && !zigo_no_io && !zigo_no_threadlocals

package zig

func (l *Library) prepareIO(s *stack) { s.prepareThreadLocals(l) }
