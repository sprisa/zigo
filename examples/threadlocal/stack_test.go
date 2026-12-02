package threadlocal

import "testing"

// With threadlocal variables, calls also prepare those, and on Linux, they use
// other call routines. The stack must not move in any of that after Zig's
// arguments are numbers. The values example has more about this.
func TestStackResults(t *testing.T) {
	requireZig(t)
	want := ThreadlocalPair{First: 7, Second: 107, Name: [8]byte{7, 7, 7, 7, 7, 7, 7, 7}}
	for n := range 900 {
		for name, f := range map[string]func() (ThreadlocalPair, error){
			"Pair":     func() (ThreadlocalPair, error) { return Pair(7), nil },
			"ManyPair": func() (ThreadlocalPair, error) { return ManyPair(1, 1, 1, 1, 1, 1, 1), nil },
			"SlowPair": func() (ThreadlocalPair, error) { return SlowPair(7) },
		} {
			done := make(chan struct{})
			go func() {
				defer close(done)
				atDepth(n, func() {
					if got, err := f(); got != want || err != nil {
						t.Errorf("at depth %d, %s = %+v, %v", n, name, got, err)
					}
				})
			}()
			<-done
		}
	}
}

//go:noinline
func atDepth(n int, f func()) {
	if n == 0 {
		f()
		return
	}
	atDepth(n-1, f)
}
