package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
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
	for _, c := range []struct{ path, want string }{
		{"/src/lib/walk.zig", "walk.zig"},
		{"/src/lib/sub/dir.zig", "sub/dir.zig"},
		{"/opt/homebrew/Cellar/zig/0.17.1/lib/zig/std/fmt.zig", "std/fmt.zig"},
		{"/tmp/zigo-123/root.zig", "root.zig"},
	} {
		if got := displayPath(c.path, "/src/lib"); got != c.want {
			t.Errorf("displayPath(%q) = %q, want %q", c.path, got, c.want)
		}
	}
}

// TestExamplesUpToDate regenerates each example and checks the committed
// files match, so generated code never drifts from the generator.
func TestExamplesUpToDate(t *testing.T) {
	if _, err := exec.LookPath("zig"); err != nil {
		t.Skip("zig is not installed")
	}
	if testing.Short() {
		t.Skip("builds Zig")
	}
	dirs, err := filepath.Glob(filepath.Join("..", "..", "examples", "*"))
	if err != nil || len(dirs) == 0 {
		t.Fatalf("no examples found: %v", err)
	}
	for _, dir := range dirs {
		t.Run(filepath.Base(dir), func(t *testing.T) {
			name := filepath.Base(dir)
			out := t.TempDir()
			if err := generate(filepath.Join(dir, name+".zig"), out, name, "ReleaseSafe", "", false); err != nil {
				t.Fatal(err)
			}
			files, err := os.ReadDir(out)
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range files {
				got, err := os.ReadFile(filepath.Join(out, f.Name()))
				if err != nil {
					t.Fatal(err)
				}
				want, err := os.ReadFile(filepath.Join(dir, f.Name()))
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(got, want) {
					t.Errorf("%s is out of date: run go generate ./examples/%s", f.Name(), name)
				}
			}
		})
	}
}
