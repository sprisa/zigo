package main

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestFastModeGroundTruth checks the boundedness analysis against
// examples/fastmode, whose function names state the truth. On every
// platform, an unbounded_* function must never be judged bounded: that
// would be a false positive, putting it on the fast path. A bounded_*
// function must be proven bounded; maybe_* functions are known false
// negatives, logged to track them.
func TestFastModeGroundTruth(t *testing.T) {
	if _, err := exec.LookPath("zig"); err != nil {
		t.Skip("zig is not installed")
	}
	if testing.Short() {
		t.Skip("builds Zig")
	}
	dir := filepath.Join("examples", "fastmode")
	cmd, err := parseArgs(generateArgs(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	c := cmd.jobs[0]
	lib, err := buildLibrary(filepath.Join(dir, c.input), c.options, false)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for _, tg := range targets {
		img := lib.images[tg.String()]
		for _, v := range sortedVerdicts(img) {
			kind, _, _ := strings.Cut(v.name, "_")
			seen[kind]++
			switch kind {
			case "unbounded":
				if v.bounded {
					t.Errorf("FALSE POSITIVE on %s: %s is judged bounded", tg, v.name)
				}
			case "bounded":
				if !v.bounded {
					t.Errorf("on %s, %s is not proven bounded: %s", tg, v.name, v.reason)
				}
			case "maybe":
				if v.bounded {
					t.Logf("on %s, %s is proven bounded", tg, v.name)
				} else {
					t.Logf("on %s, %s is a known false negative: %s", tg, v.name, v.reason)
				}
			default:
				t.Errorf("%s is not named bounded_*, unbounded_* or maybe_*", v.name)
			}
		}
	}
	for _, e := range lib.exports {
		if strings.HasPrefix(e.name, "unbounded_") && e.fast() {
			t.Errorf("FALSE POSITIVE: %s's wrapper uses the fast path", e.name)
		}
	}
	if seen["unbounded"] < len(targets)*15 || seen["bounded"] < len(targets)*10 {
		t.Errorf("examples/fastmode has %d unbounded and %d bounded cases across platforms; want more", seen["unbounded"], seen["bounded"])
	}
}
