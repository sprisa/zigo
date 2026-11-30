package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"syscall"
	"time"
)

// step is one Zig command zigo ran, and what it cost.
type step struct {
	Name string `json:"name"`
	// Seconds is wall-clock time.
	Seconds float64 `json:"seconds"`
	// PeakMemory is the peak resident memory, in bytes, of the command or
	// the largest process it waited for, such as the compiler under zig
	// build.
	PeakMemory int64 `json:"peak_memory"`
}

// stats records the cost of building a library.
type stats struct {
	Steps []step `json:"steps"`
	// Seconds is the whole run's wall-clock time.
	Seconds float64 `json:"seconds"`
	// PeakMemory is the largest step's PeakMemory.
	PeakMemory int64 `json:"peak_memory"`
}

func (s *stats) record(name string, start time.Time, ps *os.ProcessState) {
	st := step{Name: name, Seconds: time.Since(start).Seconds()}
	if ps != nil {
		if ru, ok := ps.SysUsage().(*syscall.Rusage); ok {
			st.PeakMemory = int64(ru.Maxrss)
			if runtime.GOOS != "darwin" {
				st.PeakMemory *= 1024 // Linux reports kilobytes, macOS bytes.
			}
		}
	}
	s.Steps = append(s.Steps, st)
	s.PeakMemory = max(s.PeakMemory, st.PeakMemory)
}

// summary is a one-line report for stderr.
func (s *stats) summary() string {
	var slowest step
	for _, st := range s.Steps {
		if st.Seconds > slowest.Seconds {
			slowest = st
		}
	}
	return fmt.Sprintf("built in %.1fs, peak memory %s; slowest step %s, %.1fs",
		s.Seconds, bytesString(s.PeakMemory), slowest.Name, slowest.Seconds)
}

func (s *stats) write(path string) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

func bytesString(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.2f GiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.0f MiB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%d KiB", n>>10)
}

// buildStats collects the steps of the current run.
var buildStats stats

// runStep runs cmd as a recorded step.
func runStep(name string, cmd *exec.Cmd) error {
	start := time.Now()
	err := cmd.Run()
	buildStats.record(name, start, cmd.ProcessState)
	return err
}
