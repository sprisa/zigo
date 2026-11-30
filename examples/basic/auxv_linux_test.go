package basic

import (
	"encoding/binary"
	"os"
	"testing"
	"time"
	"unsafe"
)

// auxvEntries reads the process's auxiliary vector from /proc.
func auxvEntries(t *testing.T) map[uint64]uint64 {
	t.Helper()
	data, err := os.ReadFile("/proc/self/auxv")
	if err != nil {
		t.Skip(err)
	}
	entries := map[uint64]uint64{}
	for len(data) >= 16 {
		k, v := binary.NativeEndian.Uint64(data), binary.NativeEndian.Uint64(data[8:])
		entries[k] = v
		data = data[16:]
	}
	return entries
}

// Zig sees the process's CPU features, page size and vDSO.
func TestAuxv(t *testing.T) {
	requireZig(t)
	want := auxvEntries(t)
	for _, c := range []struct {
		name string
		kind uint64
	}{{"AT_HWCAP", 16}, {"AT_HWCAP2", 26}, {"AT_CLKTCK", 17}, {"AT_SYSINFO_EHDR", 33}} {
		if got := uint64(Auxval(uint(c.kind))); got != want[c.kind] {
			t.Errorf("getauxval(%s) = %#x, want %#x", c.name, got, want[c.kind])
		}
	}
	if got := Auxval(6); got != uint(os.Getpagesize()) {
		t.Errorf("getauxval(AT_PAGESZ) = %d, want %d", got, os.Getpagesize())
	}
	// Program headers belong to the Go binary, so Zig must not see them.
	if got := Auxval(3); got != 0 {
		t.Errorf("getauxval(AT_PHDR) = %#x, want 0", got)
	}
	if want[16] == 0 {
		t.Log("the kernel reports no AT_HWCAP features")
	}
}

func TestMonotonicClock(t *testing.T) {
	requireZig(t)
	before := monotonicNow()
	z := MonotonicNs()
	after := monotonicNow()
	if z < before || z > after {
		t.Fatalf("Zig's monotonic clock %d is outside Go's [%d, %d]", z, before, after)
	}
	start := time.Now()
	for range 1000 {
		MonotonicNs()
	}
	t.Logf("1000 clock reads in %v", time.Since(start))
}

// monotonicNow reads CLOCK_MONOTONIC the way Zig does.
func monotonicNow() uint64 {
	var ts [2]int64
	clockGettime(1, unsafe.Pointer(&ts))
	return uint64(ts[0])*1e9 + uint64(ts[1])
}
