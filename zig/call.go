package zig

// Call0 through Call6 run the Zig function at offset fn from the image start
// with that many integer or pointer arguments, and return its integer or
// pointer result. Generated wrappers call them. Arguments that point into Go
// memory must come from Ptr and be kept alive until the call returns.
//
// A Zig panic panics with a *Panic. On a platform zigo does not support,
// they panic with ErrUnsupported.

func (l *Library) Call0(fn uintptr) uintptr { return l.call(fn, 0, 0, 0, 0, 0, 0) }

func (l *Library) Call1(fn, a0 uintptr) uintptr { return l.call(fn, a0, 0, 0, 0, 0, 0) }

func (l *Library) Call2(fn, a0, a1 uintptr) uintptr { return l.call(fn, a0, a1, 0, 0, 0, 0) }

func (l *Library) Call3(fn, a0, a1, a2 uintptr) uintptr { return l.call(fn, a0, a1, a2, 0, 0, 0) }

func (l *Library) Call4(fn, a0, a1, a2, a3 uintptr) uintptr {
	return l.call(fn, a0, a1, a2, a3, 0, 0)
}

func (l *Library) Call5(fn, a0, a1, a2, a3, a4 uintptr) uintptr {
	return l.call(fn, a0, a1, a2, a3, a4, 0)
}

func (l *Library) Call6(fn, a0, a1, a2, a3, a4, a5 uintptr) uintptr {
	return l.call(fn, a0, a1, a2, a3, a4, a5)
}

// Fast0 through Fast6 are Call0 through Call6 without telling Go's
// scheduler about the call, which makes them several times cheaper. Like a
// Go assembly function, the goroutine cannot be preempted during the call,
// and a garbage collection waits for it to return, so use them only for
// functions that return within microseconds and never block.

func (l *Library) Fast0(fn uintptr) uintptr { return l.fastCall(fn, 0, 0, 0, 0, 0, 0) }

func (l *Library) Fast1(fn, a0 uintptr) uintptr { return l.fastCall(fn, a0, 0, 0, 0, 0, 0) }

func (l *Library) Fast2(fn, a0, a1 uintptr) uintptr { return l.fastCall(fn, a0, a1, 0, 0, 0, 0) }

func (l *Library) Fast3(fn, a0, a1, a2 uintptr) uintptr {
	return l.fastCall(fn, a0, a1, a2, 0, 0, 0)
}

func (l *Library) Fast4(fn, a0, a1, a2, a3 uintptr) uintptr {
	return l.fastCall(fn, a0, a1, a2, a3, 0, 0)
}

func (l *Library) Fast5(fn, a0, a1, a2, a3, a4 uintptr) uintptr {
	return l.fastCall(fn, a0, a1, a2, a3, a4, 0)
}

func (l *Library) Fast6(fn, a0, a1, a2, a3, a4, a5 uintptr) uintptr {
	return l.fastCall(fn, a0, a1, a2, a3, a4, a5)
}
