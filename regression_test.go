package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func requireZigCompiler(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("zig"); err != nil {
		t.Skip("zig is not installed")
	}
	if testing.Short() {
		t.Skip("builds Zig")
	}
}

// TestBasicImage builds examples/basic and checks its images for bugs found
// before, on every platform.
func TestBasicImage(t *testing.T) {
	requireZigCompiler(t)
	dir := filepath.Join("examples", "basic")
	cmd, err := parseArgs(generateArgs(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	c := cmd.jobs[0]
	lib, err := buildLibrary(filepath.Join(dir, c.input), c.options, false)
	if err != nil {
		t.Fatal(err)
	}

	// Debug info from optimized code once lost an unused parameter, so
	// zigo reads signatures from a Debug build.
	i := slices.IndexFunc(lib.exports, func(e export) bool { return e.name == "second" })
	if i < 0 || len(lib.exports[i].params) != 2 {
		t.Errorf("second's signature lost a parameter: %+v", lib.exports)
	}

	for _, tg := range targets {
		img := lib.images[tg.String()]

		// The ELF header records offsets that depend on the build
		// directory's path, so it is cleared for reproducible images.
		if strings.HasPrefix(string(img.data), "\x7fELF") {
			t.Errorf("%s: the image starts with an ELF header", tg)
		}

		// An export has two names at one address; the function table once
		// kept whichever came first instead of Zig's qualified name.
		names := map[string]bool{}
		for _, f := range img.functions {
			names[f.name] = true
		}
		for _, name := range []string{"lookup", "lookup_fast", "add"} {
			if names[name] || !names["basic."+name] {
				t.Errorf("%s: function table has %s=%v and basic.%s=%v; want only the qualified name",
					tg, name, names[name], name, names["basic."+name])
			}
		}

		// Every line in a basic.* function is in basic.zig. Panic lines once
		// came from other compile units' leftover rows, and from code inlined
		// from std, on amd64.
		for _, f := range img.functions {
			if !strings.HasPrefix(f.name, "basic.") {
				continue
			}
			for _, l := range img.lines {
				if l.addr >= f.start && l.addr < f.end && img.files[l.file] != "basic.zig" {
					t.Errorf("%s: %s has a line in %s:%d at %#x", tg, f.name, img.files[l.file], l.line, l.addr)
				}
			}
		}
	}
}

// Regression test: zig ar x keeps each member's recorded file mode, which
// can be 0, so reading a member once failed with permission denied.
func TestArchiveMemberModes(t *testing.T) {
	requireZigCompiler(t)
	dir := t.TempDir()
	src := filepath.Join(dir, "lib.zig")
	if err := os.WriteFile(src, []byte("export fn lib_add(a: u64, b: u64) u64 { return a +% b; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	obj := filepath.Join(dir, "lib.o")
	if out, err := exec.Command("zig", "build-obj", "-target", "x86_64-linux-none", "-OReleaseSmall", src, "-femit-bin="+obj).CombinedOutput(); err != nil {
		t.Fatalf("zig build-obj: %v\n%s", err, out)
	}
	data, err := os.ReadFile(obj)
	if err != nil {
		t.Fatal(err)
	}
	// An ar archive with one member whose recorded mode is 0.
	archive := filepath.Join(dir, "lib.a")
	header := fmt.Sprintf("%-16s%-12d%-6d%-6d%-8o%-10d`\n", "lib.o/", 0, 0, 0, 0, len(data))
	content := "!<arch>\n" + header + string(data)
	if len(data)%2 == 1 {
		content += "\n"
	}
	if err := os.WriteFile(archive, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	_, exports, err := extractArchive(filepath.Join(dir, "members"), archive, "lib_")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(exports, []string{"lib_add"}) {
		t.Fatalf("exports %v, want [lib_add]", exports)
	}
}
