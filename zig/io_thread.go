//go:build (linux || darwin) && (amd64 || arm64) && !zigo_no_io && !(linux && arm64 && !zigo_no_threadlocals)

package zig

// ioThread prepares the thread for Zig each time that a call starts or
// continues. Here, there is nothing to do: either the library has no
// threadlocal variables, or on macOS, they do not depend on the thread. On
// Linux amd64, zigo does not build libraries that need this.
type ioThread struct{}

func (l *Library) ioThread(s *stack) ioThread {
	l.prepareIO(s)
	return ioThread{}
}

func (ioThread) start(fn uintptr, a *[6]uintptr, top uintptr) (r, status uintptr) {
	return startInSyscall(fn, a[0], a[1], a[2], a[3], a[4], a[5], top)
}

func (ioThread) resume(reply, top uintptr) (r, status uintptr) {
	return resumeInSyscall(reply, top)
}
