//go:build (linux || darwin) && (amd64 || arm64)

package zig

import _ "unsafe" // for go:linkname

// procPin stops the goroutine from being preempted or moved to another
// processor (P), and returns the P's index. sync.Pool uses the same hook.
//
//go:linkname procPin runtime.procPin
func procPin() int

//go:linkname procUnpin runtime.procUnpin
func procUnpin()

// A pool's fast field holds one Zig stack per P. A pinned goroutine is the
// only one running on its P, so it can use the P's stack without a lock.

// fastStack returns P pid's stack, or nil if it has none yet.
func (p *stackPool) fastStack(pid int) *stack {
	if s := p.fast.Load(); s != nil && pid < len(*s) {
		return (*s)[pid]
	}
	return nil
}

// addFastStack gives P pid a stack. It runs unpinned, since mapping memory
// is a system call.
func (p *stackPool) addFastStack(pid int) {
	s := p.get()
	p.fastMu.Lock()
	defer p.fastMu.Unlock()
	var stacks []*stack
	if old := p.fast.Load(); old != nil {
		stacks = append(stacks, *old...)
	}
	for len(stacks) <= pid {
		stacks = append(stacks, nil)
	}
	if stacks[pid] != nil {
		p.put(s)
		return
	}
	stacks[pid] = s
	p.fast.Store(&stacks)
}

// fastCall runs a Zig function without telling the scheduler, the way a Go
// assembly function runs: the goroutine is pinned to its P and cannot be
// preempted, and a garbage collection waits for the call to return. It is
// for calls that take at most microseconds.
func (l *Library) fastCall(fn, a0, a1, a2, a3, a4, a5 uintptr) uintptr {
	base := l.load()
	if !l.canFastCall() {
		return l.call(fn, a0, a1, a2, a3, a4, a5)
	}
	for {
		pid := procPin()
		s := l.stacks.fastStack(pid)
		if s == nil {
			procUnpin()
			l.stacks.addFastStack(pid)
			continue
		}
		r, panicked := l.fastCallOn(s, base+fn, a0, a1, a2, a3, a4, a5)
		if panicked != 0 {
			// Read the record before unpinning: another goroutine on this P
			// would reuse the stack.
			p := l.image.decodePanic(s.panicInfo(), base)
			procUnpin()
			panic(p)
		}
		procUnpin()
		return r
	}
}
