package main

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// buildZig is a build.zig whose build function has body.
func buildZig(body string) string {
	return "const std = @import(\"std\");\n\npub fn build(b: *std.Build) void {\n" + body + "}\n"
}

// libraryZig adds a library to build.zig, as lib, from file.
func libraryZig(file string) string {
	return `const lib = b.createModule(.{ .root_source_file = b.path("` + file + `"), .target = b.graph.host });
b.installArtifact(b.addLibrary(.{ .name = "lib", .root_module = lib }));
`
}

// moduleZig adds a module to build.zig, as name, from file.
func moduleZig(name, file string) string {
	return `const ` + name + ` = b.createModule(.{ .root_source_file = b.path("` + file + `") });
`
}

// writeFiles writes files, by path, into dir.
func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, data := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// countSteps returns how many times the last build ran a step.
func countSteps(name string) int {
	n := 0
	for _, s := range buildStats.Steps {
		if s.Name == name {
			n++
		}
	}
	return n
}

// The libraries check at compile time that each import is the right module.
func TestModules(t *testing.T) {
	requireZigCompiler(t)
	const extraBuild = `_ = b.addModule("extra", .{ .root_source_file = b.path("src/root.zig") });
`
	for _, c := range []struct {
		name, input string // input is lib/lib.zig if it is empty.
		files       map[string]string
		err         string // What the error has, if it should fail.
	}{
		{name: "indirect", files: map[string]string{
			"build.zig": buildZig(libraryZig("lib/lib.zig") + moduleZig("a", "shared/a.zig") + moduleZig("c", "shared/c.zig") +
				`lib.addImport("a", a); a.addImport("c", c);`),
			"lib/lib.zig":  `comptime { if (@import("a").value != 5) @compileError("wrong module"); } export fn f() void {}`,
			"shared/a.zig": `pub const value = @import("c").value + 1;`,
			"shared/c.zig": `pub const value = 4;`,
		}},
		{name: "circular", files: map[string]string{
			"build.zig": buildZig(libraryZig("lib/lib.zig") + moduleZig("a", "shared/a.zig") + moduleZig("c", "shared/c.zig") +
				`lib.addImport("a", a); a.addImport("c", c); c.addImport("a", a); a.addImport("main", lib);`),
			"lib/lib.zig": `pub const value = 1;
comptime { if (@import("a").sum != 7) @compileError("wrong module"); } export fn f() void {}`,
			"shared/a.zig": `pub const value = 2; pub const sum = @import("c").sum + @import("main").value;`,
			"shared/c.zig": `pub const sum = @import("a").value + 4;`,
		}},
		{name: "same name", files: map[string]string{
			"build.zig": buildZig(libraryZig("lib/lib.zig") + moduleZig("a", "shared/a.zig") + moduleZig("c", "shared/c.zig") +
				moduleZig("d", "shared/d.zig") + `lib.addImport("a", a); lib.addImport("util", c); a.addImport("util", d);`),
			"lib/lib.zig": `comptime {
    if (@import("util").value != 3 or @import("a").value != 4) @compileError("wrong module");
} export fn f() void {}`,
			"shared/a.zig": `pub const value = @import("util").value;`,
			"shared/c.zig": `pub const value = 3;`,
			"shared/d.zig": `pub const value = 4;`,
		}},
		{name: "reserved names", input: "lib/util_2.zig", files: map[string]string{
			"build.zig": buildZig(libraryZig("lib/util_2.zig") + moduleZig("a", "shared/a.zig") + moduleZig("c", "shared/c.zig") +
				moduleZig("d", "shared/d.zig") + `lib.addImport("util", a); lib.addImport("debug", c); lib.addImport("util_2", d); a.addImport("util", c);`),
			"lib/util_2.zig": `comptime {
    if (@import("util").value != 4 or @import("debug").value != 3 or @import("util_2").value != 5) @compileError("wrong module");
} export fn f() void {}`,
			"shared/a.zig": `pub const value = @import("util").value + 1;`,
			"shared/c.zig": `pub const value = 3;`,
			"shared/d.zig": `pub const value = 5;`,
		}},
		// Zig rejects modules that nothing uses: zigo's replaces a, the only
		// module that imports c.
		{name: "zigo", files: map[string]string{
			"build.zig": buildZig(libraryZig("lib/lib.zig") + moduleZig("a", "shared/a.zig") + moduleZig("c", "shared/c.zig") +
				moduleZig("d", "shared/d.zig") + `lib.addImport("zigo", a); a.addImport("c", c); lib.addImport("d", d);
d.addImport("zigo", b.createModule(.{ .root_source_file = b.path("shared/e.zig") }));`),
			"lib/lib.zig": `comptime { if (@import("d").value != 6) @compileError("wrong module"); }
export fn f(s: @import("zigo").String) usize { return s.len; }`,
			"shared/a.zig": `pub const value = @import("c").value;`,
			"shared/c.zig": `pub const value = 1;`,
			"shared/d.zig": `pub const value = @import("zigo").six;`,
			"shared/e.zig": `pub const six = 6;`,
		}},
		{name: "spaces", input: "my lib/my lib.zig", files: map[string]string{
			"build.zig":         buildZig(libraryZig("./my lib/my lib.zig") + moduleZig("a", "a dir/a file.zig") + `lib.addImport("a b", a);`),
			"my lib/my lib.zig": `comptime { if (@import("a b").value != 1) @compileError("wrong module"); } export fn f() void {}`,
			"a dir/a file.zig":  `pub const value = 1;`,
		}},
		{name: "package", files: map[string]string{
			"build.zig": buildZig(libraryZig("lib/lib.zig") + `lib.addImport("extra", b.dependency("extra", .{}).module("extra"));`),
			"build.zig.zon": `.{ .name = .infer, .version = "0.0.0", .fingerprint = 0x63225a7101234567, .paths = .{""},
.dependencies = .{ .extra = .{ .path = "vendor/extra" } } }`,
			"vendor/extra/build.zig":    buildZig(extraBuild),
			"vendor/extra/src/root.zig": `pub const value = 8;`,
			"lib/lib.zig":               `comptime { if (@import("extra").value != 8) @compileError("wrong module"); } export fn f() void {}`,
		}},
		// Modules from the first library or program, not from a test.
		{name: "test", files: map[string]string{
			"build.zig": buildZig(moduleZig("t", "lib/lib.zig") + moduleZig("a", "shared/a.zig") + moduleZig("c", "shared/c.zig") +
				`t.addImport("value", a); t.resolved_target = b.graph.host;
b.getInstallStep().dependOn(&b.addTest(.{ .root_module = t }).step);
` + libraryZig("lib/lib.zig") + `lib.addImport("value", c);`),
			"lib/lib.zig":  `comptime { if (@import("value").value != 2) @compileError("wrong module"); } export fn f() void {}`,
			"shared/a.zig": `pub const value = 1;`,
			"shared/c.zig": `pub const value = 2;`,
		}},
		{name: "compiler settings", files: map[string]string{
			"build.zig":   buildZig(libraryZig("lib/lib.zig") + moduleZig("a", "shared/a.zig") + `a.strip = true; lib.addImport("a", a);`),
			"lib/lib.zig": `comptime { _ = @import("a"); } export fn f() void {}`,
			"shared/a.zig": `const builtin = @import("builtin");
comptime {
    if (builtin.strip_debug_info or builtin.omit_frame_pointer or !builtin.position_independent_code)
        @compileError("not zigo's settings");
    if (builtin.os.tag == .linux and builtin.cpu.arch == .aarch64 and !builtin.cpu.has(.aarch64, .reserve_x28))
        @compileError("x28 is not reserved");
}`,
		}},
		{name: "not in build.zig", files: map[string]string{
			"build.zig":     buildZig(libraryZig("lib/other.zig")),
			"lib/lib.zig":   `export fn f() void {}`,
			"lib/other.zig": ``,
		}},
		{name: "missing module", err: "no module named 'a' available within module 'lib'", files: map[string]string{
			"build.zig":     buildZig(libraryZig("lib/other.zig") + moduleZig("a", "lib/a.zig") + `lib.addImport("a", a);`),
			"lib/lib.zig":   `comptime { _ = @import("a"); } export fn f() void {}`,
			"lib/a.zig":     ``,
			"lib/other.zig": ``,
		}},
		{name: "generated", err: `build.zig generates the module "config"`, files: map[string]string{
			"build.zig": buildZig(libraryZig("lib/lib.zig") + `const options = b.addOptions();
options.addOption(bool, "fast", true);
lib.addOptions("config", options);`),
			"lib/lib.zig": `comptime { _ = @import("config"); } export fn f() void {}`,
		}},
		{name: "no build.zig", files: map[string]string{
			"lib/lib.zig": `export fn f() void {}`,
		}},
		{name: "broken build.zig", err: "reading build.zig: ", files: map[string]string{
			"build.zig":   `broken`,
			"lib/lib.zig": `export fn f() void {}`,
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, c.files)
			t.Chdir(dir)
			input := c.input
			if input == "" {
				input = "lib/lib.zig"
			}
			_, err := buildLibrary(input, options{optimize: "ReleaseSafe"}, false)
			switch {
			case c.err == "" && err != nil:
				t.Fatal(err)
			case c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)):
				t.Fatalf("got error %v, want one with %q", err, c.err)
			}
			want := 0
			if _, ok := c.files["build.zig"]; ok {
				want = 1
			}
			if got := countSteps("read build.zig"); got != want {
				t.Errorf("read build.zig %d times, want %d", got, want)
			}
			// Regression test: zig build-obj once left a .zig-cache.
			for _, name := range []string{".zig-cache", "zig-out", "zig-pkg"} {
				if _, err := os.Stat(name); err == nil {
					t.Errorf("the build left %s in the project", name)
				}
			}
		})
	}
}

// zigo only uses the current directory's build.zig, for files inside it.
func TestModulesOtherDirectory(t *testing.T) {
	requireZigCompiler(t)
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"build.zig":       buildZig(libraryZig("lib/lib.zig") + moduleZig("a", "a.zig") + `lib.addImport("a", a);`),
		"a.zig":           ``,
		"lib/lib.zig":     `comptime { _ = @import("a"); } export fn f() void {}`,
		"other/build.zig": buildZig(""),
	})
	for _, c := range []struct{ dir, input string }{
		{"other", "../lib/lib.zig"}, // Outside the current directory.
		{"lib", "lib.zig"},          // build.zig is in the parent directory.
	} {
		t.Run(c.dir, func(t *testing.T) {
			t.Chdir(filepath.Join(dir, c.dir))
			_, err := buildLibrary(c.input, options{optimize: "ReleaseSafe"}, false)
			if err == nil || !strings.Contains(err.Error(), "no module named 'a'") {
				t.Errorf("got error %v, want a missing module", err)
			}
			if countSteps("read build.zig") != 0 {
				t.Error("zigo read build.zig")
			}
		})
	}
}

// Project directories do not use this, even for -add's file.
func TestModulesProject(t *testing.T) {
	requireZigCompiler(t)
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"build.zig": buildZig(`const target = b.standardTargetOptions(.{});
const optimize = b.standardOptimizeOption(.{});
const project = b.createModule(.{ .root_source_file = b.path("project.zig"), .target = target, .optimize = optimize, .pic = true });
b.installArtifact(b.addLibrary(.{ .name = "project", .root_module = project }));
const added = b.createModule(.{ .root_source_file = b.path("added.zig"), .target = target });
` + moduleZig("a", "a.zig") + `added.addImport("a", a);
b.installArtifact(b.addLibrary(.{ .name = "added", .root_module = added }));
`),
		"project.zig": `export fn f() void {}`,
		"added.zig":   `comptime { _ = @import("a"); } export fn g() void {}`,
		"plain.zig":   `export fn g() void {}`,
		"a.zig":       ``,
	})
	t.Chdir(dir)
	for _, c := range []struct{ add, err string }{
		{"", ""},
		{"plain.zig", ""},
		{"added.zig", "no module named 'a' available within module 'added'"},
	} {
		o := options{optimize: "ReleaseSafe", libPattern: "lib/libproject.a", add: c.add}
		_, err := buildLibrary(".", o, false)
		switch {
		case c.err == "" && err != nil:
			t.Errorf("-add %q: %v", c.add, err)
		case c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)):
			t.Errorf("-add %q: got error %v, want one with %q", c.add, err, c.err)
		}
		if countSteps("read build.zig") != 0 {
			t.Errorf("-add %q: zigo read build.zig's modules", c.add)
		}
	}
}

// Images must not depend on where the project is.
func TestModulesReproducible(t *testing.T) {
	requireZigCompiler(t)
	var first *library
	for _, name := range []string{"one", "another directory"} {
		dir := filepath.Join(t.TempDir(), name)
		writeFiles(t, dir, map[string]string{
			"build.zig":        buildZig(libraryZig("lib/lib.zig") + moduleZig("a", "shared/a.zig") + `lib.addImport("a", a);`),
			"lib/lib.zig":      `export fn f(n: u32) u32 { return @import("a").check(n); }`,
			"shared/a.zig":     `pub const check = @import("sub/b.zig").check;`,
			"shared/sub/b.zig": `pub noinline fn check(n: u32) u32 { if (n == 7) @panic(@src().file); return n; }`,
		})
		t.Chdir(dir)
		lib, err := buildLibrary("lib/lib.zig", options{optimize: "ReleaseSafe"}, false)
		if err != nil {
			t.Fatal(err)
		}
		if first == nil {
			first = lib
		}
		for _, platform := range slices.Sorted(maps.Keys(lib.images)) {
			img, want := lib.images[platform], first.images[platform]
			if !slices.Equal(img.data, want.data) || !slices.Equal(img.files, want.files) || !slices.Equal(img.lines, want.lines) ||
				!slices.Equal(img.functions, want.functions) {
				t.Errorf("%s: the image depends on the project's directory", platform)
			}
			if !slices.Contains(img.files, "b.zig") {
				t.Errorf("%s: the files are %q, want b.zig", platform, img.files)
			}
			for _, file := range img.files {
				if filepath.IsAbs(file) {
					t.Errorf("%s: %s is an absolute path", platform, file)
				}
			}
		}
	}
}

// Zig takes the last of two imports with the same name, so a build cannot
// show that zigo leaves out a library's own zigo, and what only it imports.
func TestModulesZigoImport(t *testing.T) {
	requireZigCompiler(t)
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"build.zig": buildZig(libraryZig("lib.zig") + moduleZig("a", "a.zig") + moduleZig("c", "c.zig") +
			`lib.addImport("zigo", a); a.addImport("c", c);`),
		"lib.zig": ``,
	})
	t.Chdir(dir)
	cache, err := cacheDir()
	if err != nil {
		t.Fatal(err)
	}
	env, err := readZigEnv()
	if err != nil {
		t.Fatal(err)
	}
	got, err := readModules(cache, env.version, filepath.Join(dir, "lib.zig"), "lib")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.deps) != 0 || len(got.modules) != 0 {
		t.Errorf("got %q and %q, want nothing", got.deps, got.modules)
	}
}

func TestModulesUnsupportedZig(t *testing.T) {
	requireZigCompiler(t)
	source := modulesSource
	defer func() { modulesSource = source }()
	modulesSource = []byte("pub fn main() void { missing(); }\n")
	_, err := helperProgram(t.TempDir(), "0.99.0", "modules", modulesSource)
	if err == nil || !strings.Contains(err.Error(), "Zig 0.99.0, which it does not support") {
		t.Fatalf("got error %v, want an unsupported Zig version", err)
	}
}

func TestParseModules(t *testing.T) {
	list := strings.Join([]string{
		"/lib.zig", "a", "1", "same", "2", "",
		"/with space/a.zig", "same", "3", "main", "0", "",
		"/b.zig", "",
		"/c.zig", "",
	}, "\x00") + "\x00"
	got, err := parseModules(list, "same")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"--dep", "a=a", "--dep", "same=same_2"}; !slices.Equal(got.deps, want) {
		t.Errorf("deps are %q, want %q", got.deps, want)
	}
	if want := []string{"--dep", "same=same_3", "--dep", "main=same", "-Ma=/with space/a.zig",
		"-Msame_2=/b.zig", "-Msame_3=/c.zig"}; !slices.Equal(got.modules, want) {
		t.Errorf("modules are %q, want %q", got.modules, want)
	}
	// The analysis relies on std's names, and zigo.zig's is zigo.
	for name, want := range map[string]string{"debug": "lib_debug", "zigo": "lib_zigo", "root": "lib_root", "lib": "lib_2"} {
		if got := uniqueName([]string{"lib"}, name); got != want {
			t.Errorf("uniqueName(%q) = %q, want %q", name, got, want)
		}
	}
	for _, bad := range []string{"/lib.zig\x00a\x00x\x00\x00", "/lib.zig\x00a\x002\x00\x00", "/lib.zig\x00\x00/a.zig\x00\x00"} {
		if _, err := parseModules(bad, "lib"); err == nil {
			t.Errorf("parseModules(%q) succeeded", bad)
		}
	}
}
