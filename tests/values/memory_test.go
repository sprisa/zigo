package values

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

// residentMemory returns how much of this process's memory is in RAM.
func residentMemory(t *testing.T) int {
	t.Helper()
	out, err := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(os.Getpid())).Output()
	if err != nil {
		data, readErr := os.ReadFile("/proc/self/statm")
		if readErr != nil {
			t.Skipf("cannot read this process's memory: %v, %v", err, readErr)
		}
		pages, err := strconv.Atoi(strings.Fields(string(data))[1])
		if err != nil {
			t.Fatal(err)
		}
		return pages * os.Getpagesize()
	}
	kib, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatal(err)
	}
	return kib << 10
}
