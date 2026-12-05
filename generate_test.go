package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestParseArgs(t *testing.T) {
	c, err := parseArgs([]string{"-O", "ReleaseFast", "-D", "a=1", "-stack", "2M", "a/a.zig", "-trim", "x_", "-D", "b=2", "b", "-fast", "f*,g", "-o", "out"})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.jobs) != 2 {
		t.Fatalf("got %d libraries, want 2", len(c.jobs))
	}
	a, b := c.jobs[0], c.jobs[1]
	for _, j := range c.jobs {
		if j.optimize != "ReleaseFast" || j.stackSize != 2<<20 || j.mode != "auto" || j.libPattern != "lib/*.a" {
			t.Errorf("%s does not have the flags for every library: %+v", j.input, j.options)
		}
	}
	if a.input != "a/a.zig" || a.trim != "x_" || !slices.Equal(a.defines, []string{"a=1", "b=2"}) || a.fast != nil || a.out != "a" {
		t.Errorf("a/a.zig has the wrong flags: %+v", a)
	}
	if b.input != "b" || b.trim != "" || !slices.Equal(b.defines, []string{"a=1"}) || !slices.Equal(b.fast, []string{"f*", "g"}) || b.out != "out" {
		t.Errorf("b has the wrong flags: %+v", b)
	}
	// One library is written to the current directory, as before.
	if c, err := parseArgs([]string{"a/a.zig"}); err != nil || c.jobs[0].out != "." {
		t.Errorf("one library's package is %+v, %v, want the current directory", c.jobs, err)
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{nil, "want a library.zig or project directory"},
		{[]string{"a.zig", "-stack", "2M"}, "a.zig: invalid value \"2M\" for flag -stack: this is for every library, so it goes before the first"},
		{[]string{"a.zig", "-keep"}, "flag keep: this is for every library"},
		{[]string{"-o", "out", "a.zig", "b.zig"}, "with several libraries, -o and -importpath go after each one"},
		{[]string{"-importpath", "x", "a.zig", "b.zig"}, "-o and -importpath go after each one"},
		{[]string{"a.zig", "-platforms", "plan9"}, "-platforms: "},
		{[]string{"a.zig", "b.zig", "-fast", "["}, "-fast: bad pattern"},
	} {
		if _, err := parseArgs(c.args); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q gives %v, want %q", c.args, err, c.want)
		}
	}
}

// Libraries that zigo generates together share a runtime, in the deepest
// directory that has their packages.
func TestSharedRuntime(t *testing.T) {
	requireZigCompiler(t)
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"go.mod":       "module example.com/m\n\ngo 1.26\n",
		"libs/a/a.zig": "pub fn add(a: u32, b: u32) u32 { return a +% b; }\n",
		"libs/b/b.zig": "const std = @import(\"std\");\npub fn twice(arena: std.mem.Allocator, s: []const u8) ![]const u8 { return std.mem.concat(arena, u8, &.{ s, s }); }\n",
		"libs/b/b.go":  "// Package bee has its own name.\npackage bee\n",
		"main/main.go": `package main

import (
	"fmt"

	"example.com/m/libs/a"
	bee "example.com/m/libs/b"
)

func main() {
	s, err := bee.Twice("ab")
	fmt.Println(a.Add(1, 2), s, err)
}
`,
	})
	t.Chdir(dir)
	jobs := func(args ...string) []job {
		c, err := parseArgs(append([]string{"-platforms", "linux/arm64,darwin/arm64"}, args...))
		if err != nil {
			t.Fatal(err)
		}
		return c.jobs
	}
	// a has its own runtime at first.
	if err := generateAll(jobs("libs/a/a.zig", "-o", "libs/a"), false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join("libs", "a", implDir, runtimeDir, "zigo.go")); err != nil {
		t.Fatal(err)
	}
	if err := generateAll(jobs("libs/a/a.zig", "libs/b/b.zig"), false); err != nil {
		t.Fatal(err)
	}
	for _, lib := range []string{"a", "b"} {
		if _, err := os.Stat(filepath.Join("libs", lib, implDir, runtimeDir)); err == nil {
			t.Errorf("libs/%s has a runtime of its own", lib)
		}
	}
	wrappers, err := os.ReadFile(filepath.Join("libs", "b", "zigo.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"package bee\n", "\"example.com/m/libs/__zigo__/zig\""} {
		if !strings.Contains(string(wrappers), want) {
			t.Errorf("libs/b/zigo.go lacks %q", want)
		}
	}
	cmd := exec.Command("go", "vet", "./...")
	cmd.Env = append(os.Environ(), "GOWORK=off", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go vet: %v\n%s", err, out)
	}
	cmd = exec.Command("go", "run", "./main")
	cmd.Env = append(os.Environ(), "GOWORK=off", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil || string(out) != "3 abab <nil>\n" {
		t.Errorf("go run: %v\n%s", err, out)
	}
	// The runtime has what either library uses: b's allocators.
	if _, err := os.Stat(filepath.Join("libs", implDir, runtimeDir, "values.go")); err != nil {
		t.Error("the shared runtime lacks values.go, which b uses")
	}

	// With a library in the directory that the runtime goes in.
	writeFiles(t, dir, map[string]string{"libs/libs.zig": "pub fn one() u32 { return 1; }\n"})
	if err := generateAll(jobs("libs/libs.zig", "-o", "libs", "libs/a/a.zig", "libs/b/b.zig"), false); err != nil {
		t.Fatal(err)
	}
	cmd = exec.Command("go", "vet", "./...")
	cmd.Env = append(os.Environ(), "GOWORK=off", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go vet: %v\n%s", err, out)
	}
	// Replacing the runtime could break a library that uses it.
	for _, c := range []struct {
		args []string
		user string
	}{
		{[]string{"libs/a/a.zig", "libs/b/b.zig"}, "libs/zigo.go"},
		{[]string{"libs/libs.zig", "-o", "libs", "libs/a/a.zig"}, "libs/b/zigo.go"},
		{[]string{"libs/libs.zig", "-o", "libs"}, "libs/a/zigo.go"},
	} {
		want := c.user + " uses the runtime in libs/__zigo__/zig too, so replacing it could break that library. Generate it in the same zigo command"
		if err := generateAll(jobs(c.args...), false); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q gives %v, want %q", c.args, err, want)
		}
	}
}

func TestSharedRuntimeErrors(t *testing.T) {
	requireZigCompiler(t)
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"go.mod":         "module example.com/m\n\ngo 1.26\n",
		"a/a.zig":        "pub fn one() u32 { return 1; }\n",
		"a/b.zig":        "pub fn two() u32 { return 2; }\n",
		"other/go.mod":   "module example.com/m/other\n\ngo 1.26\n",
		"other/c/c.zig":  "pub fn three() u32 { return 3; }\n",
		"broken/bad.zig": "pub fn bad() u32 { return \"\"; }\n",
	})
	t.Chdir(dir)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"a/a.zig", "a/b.zig"}, "a/a.zig and a/b.zig would both be in a, but a package can only have one library"},
		{[]string{"a/a.zig", "other/c/c.zig"}, "a/a.zig and other/c/c.zig are not in the same Go module, so they cannot share a runtime"},
		{[]string{"a/a.zig", "broken/bad.zig"}, "broken/bad.zig: "},
	} {
		cmd, err := parseArgs(append([]string{"-platforms", "linux/arm64"}, c.args...))
		if err != nil {
			t.Fatal(err)
		}
		if err := generateAll(cmd.jobs, false); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q gives %v, want %q", c.args, err, c.want)
		}
	}
	// Nothing was written.
	if _, err := os.Stat(filepath.Join("a", "zigo.go")); err == nil {
		t.Error("a failed run wrote a library")
	}
}
