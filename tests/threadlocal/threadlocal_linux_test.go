package threadlocal

import (
	"runtime"
	"syscall"
	"testing"
)

// std.Thread.getCurrentId caches the ID in a threadlocal variable. Since
// values do not outlast a call, it is always the calling thread's.
func TestThreadID(t *testing.T) {
	requireZig(t)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if got, want := ThreadId(), uint64(syscall.Gettid()); got != want {
		t.Fatalf("ThreadId() = %d, want %d", got, want)
	}
}
