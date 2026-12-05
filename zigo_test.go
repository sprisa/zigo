package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestExportedName(t *testing.T) {
	for _, c := range []struct{ name, trim, want string }{
		{"add", "", "Add"},
		{"walk_tree", "", "WalkTree"},
		{"ct_walk", "ct_", "Walk"},
		{"__private", "", "Private"},
		{"_", "", "Zig_"},
	} {
		if got := exportedName(c.name, c.trim); got != c.want {
			t.Errorf("exportedName(%q, %q) = %q, want %q", c.name, c.trim, got, c.want)
		}
	}
}

func TestParamName(t *testing.T) {
	for _, c := range []struct{ name, want string }{
		{"depth", "depth"},
		{"max_depth", "maxDepth"},
		{"type", "type_"},
		{"byte", "byte_"},
		{"len", "len_"},
		{"zigoR", "zigoR_"},
		{"_", "arg3"},
		{"", "arg3"},
	} {
		if got := paramName(c.name, 3); got != c.want {
			t.Errorf("paramName(%q) = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestModuleName(t *testing.T) {
	for _, c := range []struct{ path, want string }{
		{"/src/walk.zig", "walk"},
		{"/src/fast-walk.zig", "fast_walk"},
		{"/src/std.zig", "lib_std"},
		{"/src/zigo.zig", "lib_zigo"},
		{"/src/2d.zig", "lib_2d"},
	} {
		if got := moduleName(c.path); got != c.want {
			t.Errorf("moduleName(%q) = %q, want %q", c.path, got, c.want)
		}
	}
}

func TestDisplayPath(t *testing.T) {
	for _, c := range []struct{ path, libDir, want string }{
		{"/src/lib/walk.zig", "/opt/zig/lib", "walk.zig"},
		{"/src/lib/sub/dir.zig", "/opt/zig/lib", "sub/dir.zig"},
		// Homebrew's layout, and Zig's release layout.
		{"/opt/homebrew/Cellar/zig/0.17.1/lib/zig/std/fmt.zig", "/opt/homebrew/Cellar/zig/0.17.1/lib/zig", "std/fmt.zig"},
		{"/home/runner/zig-0.17.1/lib/std/fmt.zig", "/home/runner/zig-0.17.1/lib", "std/fmt.zig"},
		{"/tmp/zigo-123/root.zig", "/opt/zig/lib", "root.zig"},
	} {
		if got := displayPath(c.path, "/src/lib", c.libDir); got != c.want {
			t.Errorf("displayPath(%q) = %q, want %q", c.path, got, c.want)
		}
	}
}

// TestExamplesUpToDate regenerates each example the way its go:generate
// line does, and checks the committed files match, so generated code never
// drifts from the generator.
func TestExamplesUpToDate(t *testing.T) {
	if _, err := exec.LookPath("zig"); err != nil {
		t.Skip("zig is not installed")
	}
	if testing.Short() {
		t.Skip("builds Zig")
	}
	dirs, err := filepath.Glob(filepath.Join("examples", "*"))
	if err != nil || len(dirs) == 0 {
		t.Fatalf("no examples found: %v", err)
	}
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range append(dirs, filepath.Join("sqlite", "lib")) {
		name := strings.TrimPrefix(filepath.ToSlash(dir), "examples/")
		t.Run(name, func(t *testing.T) {
			args := generateArgs(t, dir)
			c, err := parseArgs(args)
			if err != nil {
				t.Fatal(err)
			}
			out := t.TempDir()
			// Examples run zigo in their own directory, and sqlite/lib in
			// this module's.
			base := "."
			if strings.HasPrefix(dir, "examples") {
				base = dir
			}
			jobs := c.jobs
			for i := range jobs {
				j := &jobs[i]
				real := filepath.Join(base, j.out)
				if j.importPath, err = packageImportPath(real); err != nil {
					t.Fatal(err)
				}
				rel, err := filepath.Rel(dir, real)
				if err != nil {
					t.Fatal(err)
				}
				if j.pkg == "" {
					j.pkg = filepath.Base(real)
				}
				j.out = filepath.Join(out, rel)
				if name != "modules" {
					j.input = filepath.Join(base, j.input)
					if j.add != "" {
						j.add = filepath.Join(base, j.add)
					}
				}
			}
			if name == "modules" {
				// zigo uses the current directory's build.zig.
				t.Chdir(dir)
			}
			start := time.Now()
			if err := generateAll(jobs, false); err != nil {
				t.Fatal(err)
			}
			t.Chdir(root)
			checkBudget(t, name, time.Since(start))
			err = filepath.WalkDir(out, func(path string, d os.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return err
				}
				rel, err := filepath.Rel(out, path)
				if err != nil {
					return err
				}
				got, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				want, err := os.ReadFile(filepath.Join(dir, rel))
				if err != nil {
					return err
				}
				if !bytes.Equal(got, want) {
					t.Errorf("%s is out of date: run go generate ./%s", rel, filepath.ToSlash(dir))
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			// Files that are no longer generated must go.
			err = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
				if err != nil || d.IsDir() && (d.Name() == "zig-pkg" || d.Name() == ".zig-cache") {
					if err == nil {
						err = filepath.SkipDir
					}
					return err
				}
				rel, err := filepath.Rel(dir, path)
				if err != nil || d.IsDir() || !slices.Contains(strings.Split(filepath.ToSlash(rel), "/"), implDir) {
					return err
				}
				if _, err := os.Stat(filepath.Join(out, rel)); err != nil {
					t.Errorf("%s is no longer generated: run go generate ./%s", rel, filepath.ToSlash(dir))
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

// peakMemoryBudget is the most memory building each example may take, about
// 1.5 times what it took when the budget was set, cold. A build over budget
// fails TestExamplesUpToDate; raise the budget only on purpose.
var peakMemoryBudget = map[string]int64{
	"basic":       512 << 20, // 430 MiB cold, building compiler-rt
	"streams":     512 << 20,
	"threadlocal": 512 << 20,
	"fastmode":    512 << 20,
	"functions":   512 << 20,
	"values":      512 << 20,
	"xxh64":       512 << 20,
	"io":          512 << 20,
	"tasks":       512 << 20,
	"shared":      512 << 20,
	"words":       512 << 20,
	"libc":        640 << 20,  // 430 MiB cold, building compiler-rt and libc
	"modules":     2560 << 20, // 1.7 GiB cold on Linux, where Zig compiles its build system
	"portable":    640 << 20,  // Also builds libc, with another layout
	"byvalue":     2560 << 20, // 1.7 GiB cold on Linux, 400 MiB on macOS
	"ghostty":     2 << 30,    // 1.2 GiB cold
	"sqlite/lib":  2560 << 20, // 1.7 GiB cold on Linux, 1 GiB on macOS
}

// checkBudget checks the last build's peak memory against its budget, and on
// GitHub Actions adds its time and memory to the job summary. Time varies
// too much between runners for a limit; the summary shows it.
func checkBudget(t *testing.T, example string, took time.Duration) {
	t.Helper()
	peak := buildStats.PeakMemory
	t.Logf("%s: built in %.1fs, peak memory %s", example, took.Seconds(), bytesString(peak))
	if budget, ok := peakMemoryBudget[example]; !ok {
		t.Errorf("%s has no peak memory budget in peakMemoryBudget", example)
	} else if peak > budget {
		t.Errorf("%s: building took %s of memory, over its %s budget", example, bytesString(peak), bytesString(budget))
	}
	if path := os.Getenv("GITHUB_STEP_SUMMARY"); path != "" {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		fmt.Fprintf(f, "| %s | %s | %.1fs | %s |\n", example, runtime.GOARCH, took.Seconds(), bytesString(peak))
	}
}

// generateArgs returns the zigo arguments from a package's go:generate line.
// Examples run zigo in their own directory. sqlite/lib is in another module,
// so it runs zigo in this one's, and its paths start here.
func generateArgs(t *testing.T, dir string) []string {
	t.Helper()
	prefix := "//go:generate go run ../.. "
	if !strings.HasPrefix(dir, "examples") {
		prefix = "//go:generate go run -C ../.. . "
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for line := range strings.Lines(string(data)) {
			if rest, ok := strings.CutPrefix(strings.TrimSpace(line), prefix); ok {
				return strings.Fields(rest)
			}
		}
	}
	t.Fatalf("no %q line in %s", prefix, dir)
	return nil
}
