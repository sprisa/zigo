package main

import (
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestParsePlatforms(t *testing.T) {
	for _, c := range []struct{ list, want, constraint string }{
		{"", "linux/amd64, linux/arm64, darwin/amd64, darwin/arm64", "(linux && (amd64 || arm64)) || (darwin && (amd64 || arm64))"},
		{"linux", "linux/amd64, linux/arm64", "(linux && (amd64 || arm64))"},
		{"darwin/arm64, linux/amd64,darwin/arm64", "linux/amd64, darwin/arm64", "(linux && amd64) || (darwin && arm64)"},
	} {
		got, err := parsePlatforms(c.list)
		if err != nil || joinTargets(got) != c.want || buildConstraint(got) != c.constraint {
			t.Errorf("%q is %s, %q, %v", c.list, joinTargets(got), buildConstraint(got), err)
		}
	}
	for _, list := range []string{"windows", "linux,", "arm64", "darwin/386"} {
		if got, err := parsePlatforms(list); err == nil {
			t.Errorf("%q is %s", list, joinTargets(got))
		}
	}
}

// debug/macho removes the _ that Mach-O adds to names with a dot, but not to
// others. Removing one from every name once changed some of Zig's names, and
// stopped zigo from finding the signal stack.
func TestMachoName(t *testing.T) {
	for name, want := range map[string]string{
		"_add": "add", "__exit": "_exit", "debug.panic": "debug.panic", "_private.f": "_private.f", "_open$NOCANCEL": "open$NOCANCEL",
	} {
		if got := machoName(name); got != want {
			t.Errorf("%s is %s, want %s", name, got, want)
		}
	}
}

var testRanges = []machoRange{{0, 0x1000}, {0x4000, 0x100}}

func TestDecodeRebases(t *testing.T) {
	decode := func(table ...byte) (slots []uint32, err error) {
		err = decodeRebases(table, testRanges, func(slot uint32) { slots = append(slots, slot) })
		return slots, err
	}
	for _, c := range []struct {
		table []byte
		want  []uint32
	}{
		{nil, nil},
		{[]byte{0x11, 0x21, 0x10, 0x52, 0x00}, []uint32{0x4010, 0x4018}},
		{[]byte{0x11, 0x21, 0x00, 0x60, 0x03}, []uint32{0x4000, 0x4008, 0x4010}},
		{[]byte{0x11, 0x21, 0x00, 0x30, 0x20, 0x42, 0x51}, []uint32{0x4030}},
		{[]byte{0x11, 0x21, 0x00, 0x70, 0x10, 0x51}, []uint32{0x4000, 0x4018}},
		{[]byte{0x11, 0x21, 0x08, 0x80, 0x02, 0x08, 0x51}, []uint32{0x4008, 0x4018, 0x4028}},
		{[]byte{0x11, 0x20, 0x80, 0x02, 0x51}, []uint32{0x100}},
	} {
		if got, err := decode(c.table...); err != nil || !slices.Equal(got, c.want) {
			t.Errorf("% x is %#x, %v, want %#x", c.table, got, err, c.want)
		}
	}
	for _, table := range [][]byte{
		{0x51},                               // No segment.
		{0x12},                               // A type only 32-bit platforms use.
		{0x22, 0x00, 0x51},                   // No such segment.
		{0x21, 0xf9, 0x01, 0x51},             // Only 7 bytes are left.
		{0x21, 0x80, 0x02, 0x51},             // After its end.
		{0x21, 0x00, 0x60, 0xff, 0xff, 0x7f}, // Too many.
		{0x21}, {0x21, 0x80}, {0xf0},
		{0x21, 0x00, 0x30, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x01},
	} {
		if got, err := decode(table...); err == nil {
			t.Errorf("% x is %#x, want an error", table, got)
		}
	}
}

func TestDecodeBinds(t *testing.T) {
	decode := func(lazy bool, table string) (imports []machoImport, err error) {
		err = decodeBinds([]byte(table), lazy, testRanges, func(im machoImport) { imports = append(imports, im) })
		return imports, err
	}
	for _, c := range []struct {
		lazy  bool
		table string
		want  []machoImport
	}{
		{false, "\x11\x40_malloc\x00\x51\x71\x08\x90\x00ignored", []machoImport{{slot: 0x4008, name: "_malloc"}}},
		{false, "\x11\x41_new\x00\x51\x60\x7c\x71\x00\x90\x60\x04\xb1\x90",
			[]machoImport{{slot: 0x4000, name: "_new", weak: true, addend: -4}, {slot: 0x4008, name: "_new", weak: true, addend: 4},
				{slot: 0x4018, name: "_new", weak: true, addend: 4}}},
		{false, "\x40_a\x00\x71\x00\xa0\x10\xc0\x02\x08\x80\x08\x90",
			[]machoImport{{slot: 0x4000, name: "_a"}, {slot: 0x4018, name: "_a"}, {slot: 0x4028, name: "_a"}, {slot: 0x4040, name: "_a"}}},
		// In the lazy table, DONE ends each pointer, not the table.
		{true, "\x71\x00\x11\x40_a\x00\x90\x00\x71\x08\x20\x01\x40_b\x00\x90\x00\x00",
			[]machoImport{{slot: 0x4000, name: "_a"}, {slot: 0x4008, name: "_b"}}},
	} {
		if got, err := decode(c.lazy, c.table); err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%q is %+v, %v, want %+v", c.table, got, err, c.want)
		}
	}
	for _, table := range []string{"\x90", "\x71\x00\x90", "\x40_a", "\x40_a\x00\x90", "\x40_a\x00\x72\x00\x90", "\x52", "\xd0", "\x60\x80", "\x40_a\x00\x71\x00\xc0\xff\x7f\x00"} {
		if got, err := decode(false, table); err == nil {
			t.Errorf("%q is %+v, want an error", table, got)
		}
	}
}

// Whatever a table has, pointers are always inside their segments, and
// decoding it ends.
func TestDecodeDamagedFixups(t *testing.T) {
	inside := func(slot uint32) bool {
		return slices.ContainsFunc(testRanges, func(r machoRange) bool {
			return uint64(slot) >= r.start && uint64(slot)+8 <= r.start+r.size
		})
	}
	rng := rand.New(rand.NewPCG(5, 6))
	ops := []byte{0x00, 0x10, 0x11, 0x20, 0x21, 0x30, 0x40, 0x51, 0x60, 0x70, 0x71, 0x80, 0x90, 0xa0, 0xb1, 0xc0, 0xff}
	for range 100_000 {
		table := make([]byte, rng.IntN(24))
		for i := range table {
			if table[i] = byte(rng.Uint32()); rng.IntN(2) == 0 {
				table[i] = ops[rng.IntN(len(ops))]
			}
		}
		decodeRebases(table, testRanges, func(slot uint32) {
			if !inside(slot) {
				t.Fatalf("rebases % x have a pointer at %#x", table, slot)
			}
		})
		for _, lazy := range []bool{false, true} {
			decodeBinds(table, lazy, testRanges, func(im machoImport) {
				if !inside(im.slot) {
					t.Fatalf("binds % x have a pointer at %#x", table, im.slot)
				}
			})
		}
	}
}

// Code that makes Linux's system calls compiles for macOS, but would make
// others there.
func TestSystemCalls(t *testing.T) {
	for _, c := range []struct {
		goarch string
		code   []byte
		want   []int
	}{
		{"arm64", []byte{0xc0, 0x03, 0x5f, 0xd6, 0x01, 0x00, 0x00, 0xd4, 0x01, 0x10, 0x00, 0xd4}, []int{4, 8}}, // ret; svc 0; svc 0x80
		{"arm64", []byte{0x00, 0x00, 0x20, 0xd4}, nil},                                                         // brk
		{"amd64", []byte{0x90, 0x0f, 0x05, 0xcd, 0x80, 0xc3}, []int{1, 3}},                                     // nop; syscall; int 0x80; ret
		{"amd64", []byte{0xb8, 0x0f, 0x05, 0x00, 0x00, 0xcc}, nil},                                             // mov eax, 0x50f; int3
	} {
		if got := systemCalls(c.code, c.goarch, func(int) int { return len(c.code) }); !slices.Equal(got, c.want) {
			t.Errorf("%s: % x has system calls at %v, want %v", c.goarch, c.code, got, c.want)
		}
	}

	const source = `const linux = @import("std").os.linux;
		export fn pid() i32 { return @intCast(linux.syscall0(.getpid)); }`
	for _, tg := range []target{darwinAMD64, darwinARM64} {
		_, err := buildSource(t, source, options{platforms: []target{tg}})
		if err == nil || !strings.Contains(err.Error(), "makes system calls itself") || !strings.Contains(err.Error(), "syscall0") {
			t.Errorf("%s: got error %v", tg, err)
		}
	}
	if lib, err := buildSource(t, source, options{platforms: []target{linuxARM64}}); err != nil || len(lib.images) != 1 {
		t.Errorf("only for Linux: %v", err)
	}
	if _, err := buildSource(t, source, options{}); err == nil || !strings.Contains(err.Error(), "choose others with -platforms") {
		t.Errorf("for every platform: got error %v", err)
	}
}

// Regression test: the code's addresses depended on how long the temporary
// directory's path was, so each machine generated different files.
func TestDarwinReproducible(t *testing.T) {
	requireZigCompiler(t)
	images := map[string][]byte{}
	for _, name := range []string{"a", strings.Repeat("long", 20)} {
		dir := filepath.Join(t.TempDir(), name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("TMPDIR", dir)
		lib, err := buildLibrary(filepath.Join("examples", "threadlocal", "threadlocal.zig"), options{optimize: "ReleaseSafe"}, false)
		if err != nil {
			t.Fatal(err)
		}
		for platform, img := range lib.images {
			symbols, err := img.packSymbols()
			if err != nil {
				t.Fatal(err)
			}
			data := slices.Concat(img.data, img.packImports(), symbols)
			if other, ok := images[platform]; ok && !slices.Equal(other, data) {
				t.Errorf("%s: the image depends on the temporary directory", platform)
			}
			images[platform] = data
		}
	}
}

// A library only for macOS gets its signatures from a macOS build.
func TestOnlyDarwin(t *testing.T) {
	lib, err := buildSource(t, `export fn f(first: i32, unused: u8, p: *const f32) bool {
		_ = unused;
		return p.* > @as(f32, @floatFromInt(first));
	}`, options{platforms: []target{darwinAMD64, darwinARM64}})
	if err != nil {
		t.Fatal(err)
	}
	if len(lib.images) != 2 || len(lib.exports) != 1 || lib.exports[0].describe() != "f(first int32, unused uint8, p *float32) bool" {
		t.Fatalf("got %d images, and %+v", len(lib.images), lib.exports)
	}
	for _, tg := range []target{darwinAMD64, darwinARM64} {
		img := lib.images[tg.String()]
		// Each object's lines have its own addresses, which zigo must move.
		for _, f := range img.functions {
			if f.name != "lib.f" {
				continue
			}
			lines := 0
			for _, l := range img.lines {
				if l.addr >= f.start && l.addr < f.end && img.files[l.file] == "lib.zig" && l.line >= 1 && l.line <= 3 {
					lines++
				}
			}
			if lines == 0 {
				t.Errorf("%s: f has no lines", tg)
			}
		}
		if !slices.ContainsFunc(img.functions, func(f function) bool { return f.name == "lib.f" }) {
			t.Errorf("%s: there is no lib.f", tg)
		}
	}
}

// buildC builds a library from C source.
func buildC(t *testing.T, source string, platforms ...target) (*library, error) {
	t.Helper()
	requireZigCompiler(t)
	dir := t.TempDir()
	for name, data := range map[string]string{
		"lib.c": source,
		"build.zig": `const std = @import("std");
pub fn build(b: *std.Build) void {
    const module = b.createModule(.{
        .target = b.standardTargetOptions(.{}),
        .optimize = b.standardOptimizeOption(.{}),
        .link_libc = true,
        .pic = true,
        .stack_protector = false,
        .sanitize_c = .off,
    });
    module.addCSourceFile(.{ .file = b.path("lib.c") });
    b.installArtifact(b.addLibrary(.{ .name = "lib", .root_module = module }));
}
`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return buildLibrary(dir, options{optimize: "ReleaseSafe", libPattern: "lib/*.a", platforms: platforms}, false)
}

func TestDarwinUnsafeFunctions(t *testing.T) {
	for source, want := range map[string]string{
		"#include <unistd.h>\nint f(void) { return fork(); }":                                        "fork starts a process",
		"#include <signal.h>\nint f(void) { return sigaction(SIGINT, 0, 0); }":                       "sigaction changes signal handling",
		"#include <pthread.h>\nvoid f(void) { pthread_exit(0); }":                                    "pthread_exit acts on threads",
		"int no_such_function(void);\nint f(void) { return no_such_function(); }":                    "no_such_function",
		"#include <unistd.h>\nstatic int g(void) { return fork(); }\nint f(int x) { return x; }":     "",
		"#include <stdlib.h>\n#include <assert.h>\nvoid f(int x) { assert(x); if (x > 2) abort(); }": "",
		"#include <stdio.h>\nint f(void) { return fprintf(stderr, \"%d\", fileno(stdout)); }":        "",
		"#include <math.h>\ndouble g(double);\ndouble f(double x) { return sin(x) + cos(x) + x; }\n": "",
	} {
		_, err := buildC(t, source, darwinARM64)
		if (err == nil) != (want == "") || err != nil && !strings.Contains(err.Error(), want) {
			t.Errorf("%s\ngives %v, want %q", source, err, want)
		}
	}
}

// Zig's signal stack for threads needs 256 KiB of threadlocal variables. On
// macOS, it was in every project that used its own std_options, and stopped
// them from loading. Other variables that large are an error.
func TestDarwinSignalStack(t *testing.T) {
	requireZigCompiler(t)
	dir := filepath.Join("examples", "byvalue")
	cmd, err := parseArgs(generateArgs(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	c := cmd.jobs[0]
	for _, optimize := range []string{"ReleaseSafe", "Debug"} {
		c.optimize, c.platforms = optimize, []target{darwinAMD64, darwinARM64}
		lib, err := buildLibrary(filepath.Join(dir, c.input), c.options, false)
		if err != nil {
			t.Errorf("%s: %v", optimize, err)
			continue
		}
		for name, img := range lib.images {
			if tl := img.threadLocals; tl != nil && tl.memSize > 1024 {
				t.Errorf("%s, %s: %d bytes of threadlocal variables", optimize, name, tl.memSize)
			}
		}
	}

	_, err = buildSource(t, `threadlocal var big: [20 << 10]u8 = @splat(0);
		export fn f(i: usize) u8 { big[i] += 1; return big[i / 2]; }`, options{})
	if err == nil || !strings.Contains(err.Error(), "its threadlocal variables need 20.0 KiB, but zigo supports up to 16.0 KiB") {
		t.Errorf("with too many threadlocal variables: %v", err)
	}
}

// On arm64, macOS passes a struct of one 32-bit integer on the stack as 8
// bytes, but an integer as 4. Zig's packed structs are passed as integers,
// but look the same as another struct whose only field is called bits. So
// zigo skips functions where it matters and it cannot tell.
func TestUnclearStruct(t *testing.T) {
	const source = `const Packed = packed struct(u32) { a: u16, b: u16 };
		const Plain = extern struct { n: u32 };
		const Wide = packed struct(u64) { a: u32, b: u32 };
		fn Late(comptime T: type) type {
			return struct {
				fn f(a: u64, b: u64, c: u64, d: u64, e: u64, g: u64, h: u64, i: u64, v: T, w: T) callconv(.c) u64 {
					return a + b + c + d + e + g + h + i + @as(*const u8, @ptrCast(&v)).* + @as(*const u8, @ptrCast(&w)).*;
				}
			};
		}
		comptime {
			@export(&Late(Packed).f, .{ .name = "late_packed" });
			@export(&Late(Plain).f, .{ .name = "late_plain" });
			@export(&Late(Wide).f, .{ .name = "late_wide" });
		}
		export fn early(a: u64, v: Packed) u64 { return a + v.a; }`
	for _, c := range []struct {
		platforms []target
		skipped   []string
	}{
		{nil, []string{"late_packed"}},
		{[]target{linuxAMD64, linuxARM64, darwinAMD64}, nil},
	} {
		lib, err := buildSource(t, source, options{platforms: c.platforms})
		if err != nil {
			t.Fatal(err)
		}
		var skipped []string
		for _, s := range lib.skips {
			skipped = append(skipped, s.name)
			if !strings.Contains(s.reason, "on darwin/arm64, it has a packed struct") {
				t.Errorf("%s was skipped because: %s", s.name, s.reason)
			}
		}
		if !slices.Equal(skipped, c.skipped) {
			t.Errorf("on %s: skipped %v, want %v", joinTargets(c.platforms), skipped, c.skipped)
		}
	}
}
