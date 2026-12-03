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

func TestReadFunction(t *testing.T) {
	description := func(parts ...string) string { return strings.Join(parts, "\x00") + "\x00" }
	good := []string{"function", "list", "[]const u8, lib.Item__struct_12", "true", "true", "false", "true", "true",
		"2", "NotFound", "a name",
		"3", "allocator", "direct", "pointer", "struct", "lib.Item__struct_12", "32", "2", "ok", "0", "bool", "name", "8", "optional", "string",
		"value", "slice", "enum", "lib.Phase", "uint8", "1", "waiting", "0"}
	for _, after := range []string{"", "other\x00data"} {
		f, err := readFunction(description(good...) + after)
		if err == nil {
			t.Fatalf("read a struct of 16 bytes as 32: %+v", f)
		}
	}
	good[17] = "16"
	for _, after := range []string{"", "other\x00data"} {
		f, err := readFunction(description(good...) + after)
		if err != nil {
			t.Fatal(err)
		}
		if f.name != "list" || !f.fails || !f.out || f.optional || !f.memory || !f.canceled || f.problem != "" ||
			!slices.Equal(f.errors, []string{"NotFound", "a name"}) || len(f.params) != 3 {
			t.Errorf("read %+v", f)
		}
		if f.params[0].mode != modeAllocator || f.params[1].mode != modeDirect || f.params[2].mode != modePointer {
			t.Errorf("read the parameters %+v", f.params)
		}
		if got, want := f.params[2].typ.shape()+" "+f.result.typ.shape(), "struct{ok bool; name *string} []enum uint8 [{waiting 0 }]"; got != want {
			t.Errorf("read the types %s, want %s", got, want)
		}
		if strings.Contains(f.types, "12") || !strings.Contains(f.types, "waiting") || strings.Contains(f.types, "other") {
			t.Errorf("its types are %q", f.types)
		}
	}
	if f, err := readFunction(description("skip", "f", "it is generic")); err != nil || f.name != "f" || f.problem != "it is generic" {
		t.Errorf("read %+v, %v", f, err)
	}
	if f, err := readFunction(description("function", "two words", "void", "false", "false", "false", "false", "false", "0", "0", "direct")); err != nil ||
		f.problem != `"two words" does not make a Go function's name; give it a name of letters, digits and underscores` {
		t.Errorf("read %+v, %v", f, err)
	}
	for n := range len(good) {
		if f, err := readFunction(description(good[:n]...)); err == nil {
			t.Errorf("read %d parts as %+v", n, f)
		}
	}
	for _, c := range []struct {
		part int
		to   string
	}{
		{0, "other"}, {3, "yes"}, {7, "yes"}, {8, ""}, {8, "x"}, {8, "-1"}, {8, "99999999999999"}, {11, "40"}, {12, "other"}, {17, "24"}, {17, "x"},
		{18, "3"}, {20, "1"}, {21, "complex128"}, {23, "4"}, {24, "outer"}, {26, "outer"}, {27, "list"}, {31, "1.5"},
	} {
		parts := slices.Clone(good)
		parts[c.part] = c.to
		if f, err := readFunction(description(parts...)); err == nil && c.part != 30 {
			t.Errorf("with part %d %q, read %+v", c.part, c.to, f)
		}
	}
}

// vetLibrary checks that a generated library compiles on every platform, and
// returns its zigo.go.
func vetLibrary(t *testing.T, dir string) string {
	t.Helper()
	for _, platform := range []string{"linux/amd64", "linux/arm64", "darwin/amd64", "darwin/arm64", "windows/amd64", "js/wasm"} {
		goos, goarch, _ := strings.Cut(platform, "/")
		cmd := exec.Command("go", "vet", ".")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch, "CGO_ENABLED=0", "GOWORK=off")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%s: %v\n%s", platform, err, out)
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, "zigo.go"))
	if err != nil {
		t.Fatal(err)
	}
	checkComments(t, data)
	return string(data)
}

// Each pub function becomes a Go function, or zigo.go says why not. Nothing
// else does.
func TestFunctionProblems(t *testing.T) {
	requireZigCompiler(t)
	many := func(n int) string { return strings.TrimSuffix(strings.Repeat("_: u8, ", n), ", ") }
	cases := []struct{ name, source, want string }{
		{"generic", "(_: anytype) void {}", "it is generic; add a pub fn with concrete types that calls it"},
		{"comptimeParam", "(comptime n: u8) u8 { return n; }", "it is generic; add a pub fn"},
		{"genericResult", "(comptime T: type, v: T) T { return v; }", "it is generic; add a pub fn"},
		{"wide", "(_: u128) void {}", "u128 is not supported; use an integer of up to 64 bits"},
		{"half", "(_: f16) void {}", "f16 is not supported; use f32 or f64"},
		{"wideEnum", "(_: enum(u65) { a }) void {}", "use an enum with up to 64 bits"},
		{"sentinel", "(_: [:0]const u8) void {}", "do not end with a 0. Take a []const u8"},
		{"aligned", "(_: []align(16) const u8) void {}", "do not have its alignment. Take a slice without align"},
		{"volatileSlice", "(_: []volatile u8) void {}", "[]volatile u8 is not supported; use a slice without volatile or allowzero"},
		{"mutable", "(_: [][]const u8) void {}", "[][]const u8 is not supported, because Go would not see changes to it"},
		{"mutableEnums", "(_: []enum { a, b }) void {}", "because Go would not see changes to it"},
		{"pointers", "(_: []const *u8) void {}", "*u8 is not supported in a struct, slice or result; take it as a parameter of its own, or use a slice or an index"},
		{"sentinels", "(_: []const [:0]const u8) void {}", "do not end with a 0"},
		{"otherSentinel", "(_: [:1]const u16) void {}", "do not end with a sentinel. Take a slice without one"},
		{"zeroSentinel", "(_: [:0]const u32) void {}", "do not end with a sentinel. Take a slice without one"},
		{"optionalPointers", "(_: []const ?*u8) void {}", "?*u8 is not supported in a struct, slice or result; take it as a parameter"},
		{"optionalOptional", "(_: ??u8) void {}", "??u8 is not supported; use one ?"},
		{"optionalError", "() ?error{A} { return null; }", "result: an error is only supported as what a function fails with; return it as one, as in !void"},
		{"empty", "(_: struct {}) void {}", "use a struct with named fields"},
		{"tuple", "(_: struct { u8, u8 }) void {}", "use a struct with named fields"},
		{"noArray", "(_: struct { a: u8, b: [0]u8 }) void {}", "field b: [0]u8 is not supported; leave it out, or use an array of at least one element"},
		{"comptimeField", "(_: struct { a: u8, comptime b: u8 = 1 }) void {}", "field b is comptime, which is not supported; make it a constant declared in the struct"},
		{"atomic", "(_: struct { a: std.atomic.Value(u32) }) void {}", "field a: atomic.Value(u32) is not supported, because a copy of it would not be atomic; keep it in Zig's memory"},
		{"arrayList", "(_: std.ArrayList(u8)) void {}", "field items: []u8 is not supported in a struct"},
		{"arrayLists", "(_: []const std.ArrayList(u8)) void {}", "field items: []u8 is not supported in a struct"},
		{"allocatorField", "(_: struct { a: std.mem.Allocator }) void {}", "field a: std.mem.Allocator is only supported as a parameter of its own; take it as one, rather than as part of another type or a result"},
		{"map", "(_: std.StringHashMapUnmanaged(u8)) void {}", "is not supported"},
		{"vector", "(_: @Vector(4, f32)) void {}", "@Vector(4, f32) is not supported; use an array"},
		{"nothing", "(_: void) void {}", "parameter 1: void is not supported; leave it out"},
		{"errorParam", "(_: error{A}) void {}", "parameter 1: an error is only supported as what a function fails with; return it as one"},
		{"errorUnionParam", "(_: error{A}!u8) void {}", "parameter 1: an error union is only supported as a result; take the value without the error"},
		{"errorResult", "() error{A} { return error.A; }", "result: an error is only supported as what a function fails with; return it as one"},
		{"never", "() noreturn { @panic(\"never\"); }", "result: noreturn is not supported; return void"},
		{"string", "() zigo.String { return undefined; }", "result: returning string is not supported; return a []const u8 or another slice"},
		{"packed3", "(_: packed struct(u3) { a: u3 }) void {}", "use a packed struct of 8, 16, 32 or 64 bits"},
		{"packedUnion", "(_: packed union { a: u8, b: i8 }) void {}", "is not supported; use an extern union"},
		{"tagged", "(_: union(enum) { a: u8 }) void {}", "use an extern union"},
		{"taggedField", "() struct { a: union(enum) { a: u8 } } { return undefined; }", "field a: "},
		{"pointerUnion", "() !extern union { p: *u8 } { return error.A; }", "Go's garbage collector would not see"},
		{"many13", "(" + many(13) + ") void {}", "it needs 13 parameters, with those that zigo adds for its result and memory, but can have 12; pass some of them in a struct"},
		{"many12", "(" + many(12) + ") !u8 { return 1; }", "it needs 13 parameters"},
		{"many11", "(" + many(11) + ", _: std.mem.Allocator) !u8 { return 1; }", "it needs 13 parameters"},

		// What these return or keep would be freed after the call.
		{"allocPointer", "(a: std.mem.Allocator) !*u32 { return a.create(u32); }", "its result is a *u32, which could keep memory from its allocator, but zigo frees that after the call; use an allocator of its own for what must last, such as std.heap.smp_allocator"},
		{"allocOptional", "(a: std.mem.Allocator) ?*u32 { return a.create(u32) catch null; }", "its result is a ?*u32, which could keep memory"},
		{"allocMany", "(a: std.mem.Allocator) ![*]u8 { return (try a.alloc(u8, 1)).ptr; }", "its result is a [*]u8, which could keep memory"},
		{"allocStruct", "(a: std.mem.Allocator) !extern struct { p: *u32 } { return .{ .p = try a.create(u32) }; }", "which could keep memory"},
		{"allocHandle", "(_: std.mem.Allocator, _: *Handle) void {}", "parameter 2 is a *lib.Handle, which could keep memory from its allocator, but zigo frees that after the call; use an allocator of its own"},
		{"allocOptionalHandle", "(_: std.mem.Allocator, _: ?*Handle) void {}", "parameter 2 is a ?*lib.Handle, which could keep memory"},
		{"allocConstHandle", "(_: std.mem.Allocator, _: *const ConstHandle) void {}", "parameter 2 is a *const lib.ConstHandle, which could keep memory"},
		{"allocList", "(_: std.mem.Allocator, _: *std.ArrayList(u8)) void {}", "which could keep memory"},
		{"allocPointerPointer", "(_: std.mem.Allocator, _: **u32) void {}", "parameter 2 is a **u32, which could keep memory"},
		{"allocOpaque", "(_: std.mem.Allocator, _: *anyopaque) void {}", "parameter 2 is a *anyopaque, which could keep memory"},
		{"allocConstOpaque", "(_: std.mem.Allocator, _: *const anyopaque) void {}", "parameter 2 is a *const anyopaque, which could keep memory"},
		{"allocFunction", "(_: std.mem.Allocator, _: *const fn () void) void {}", "which could keep memory"},

		// What these return could point into a copy.
		{"intoStruct", "(p: *const Copied) *const u64 { return &p.b; }", "its result is a *const u64, which could point into parameter 1, but that is a copy that only lasts for the call; return a copy, made with an allocator parameter"},
		{"intoOptional", "(_: u8, p: ?*Copied) error{A}!?*const u64 { return if (p) |v| &v.b else null; }", "which could point into parameter 2"},
		{"intoArray", "(p: *const Copied) [*]const u16 { return &p.c; }", "which could point into parameter 1"},
		{"intoBytes", "(p: *const Copied) [*]const u8 { return std.mem.asBytes(p); }", "which could point into parameter 1"},
		{"intoPart", "(p: *const Copied) *const Copied.Inner { return &p.d; }", "which could point into parameter 1"},
		{"intoAnything", "(p: *Copied) *anyopaque { return p; }", "which could point into parameter 1"},
		{"intoExtern", "(p: *const Copied) extern struct { p: *const u64 } { return .{ .p = &p.b }; }", "which could point into parameter 1"},

		{"platform", "(_: if (builtin.os.tag == .linux) u32 else u16) void {}", "its parameters or result are different on darwin/amd64; use types of the same size on every platform, such as u32 rather than c_long, or -platforms for those that have the same"},
		{"platformField", "(_: struct { a: if (builtin.os.tag == .linux) u64 else u32, b: u8, c: u8 }) !void {}", "are different on darwin/amd64"},
		{"platformEnum", "() !(if (builtin.os.tag == .linux) enum { a, b } else enum { b, a }) { return .a; }", "are different on darwin/amd64"},
		{"platformResult", "() !if (builtin.cpu.arch == .aarch64) u8 else i8 { return 1; }", "are different on linux/amd64"},
		{"platformFails", "() if (builtin.os.tag == .linux) u8 else error{A}!u8 { return 1; }", "are different on darwin/amd64"},
		{"platformOptional", "() if (builtin.os.tag == .linux) u8 else ?u8 { return 1; }", "are different on darwin/amd64"},
		{"platformProblem", "(_: if (builtin.os.tag == .linux) u32 else u128) void {}", "on darwin/amd64, parameter 1: u128 is not supported"},
		{`@"two words"`, "() void {}", `"two words" does not make a Go function's name; give it a name of letters, digits and underscores`},
	}
	source := `
const builtin = @import("builtin");
const other = struct {
    pub fn onlyLinux() void {}
    pub fn onlyDarwin() void {}
};
pub inline fn inlined() void {}
pub const missing = if (builtin.os.tag == .linux) other.onlyLinux else {};
pub const extra = if (builtin.os.tag == .linux) {} else other.onlyDarwin;

// Not functions, or not for Go.
fn private() void {}
pub const Type = struct { pub fn method() void {} };
pub const pointer = &private;
pub var variable: u32 = 1;
pub extern fn getpid() c_int;
pub fn c() callconv(.c) void {}
pub const panic = std.debug.FullPanic(std.debug.defaultPanic);

const Handle = struct { list: []const u8, next: ?*Handle };
const ConstHandle = struct { data: *[]u8 };

// Anonymous types' names have numbers, which can depend on the platform.
pub fn anonymous(_: if (builtin.os.tag == .linux) struct { a: u8 } else struct { a: u8 }) void {}
// These use allocators safely.
pub fn allocValues(_: std.mem.Allocator, _: []const u8, _: []u8, _: *u32, _: *const Plain, _: *struct { text: []const u8 }) ![]const []const u8 {
    return &.{};
}
const Plain = struct { n: u32, p: ?*const u32 };
const Copied = struct { a: bool, b: u64, c: [4]u16, d: Inner, const Inner = struct { x: f32 }; };
// A Handle cannot be in a Copied, so this cannot point into one.
pub fn makeHandle(_: *const Copied, _: ?*Copied) error{A}!*Handle { return error.A; }
// Go has the same struct as Zig, so what this points into is Go's.
pub fn intoSame(p: *const extern struct { a: u64, b: u64 }) *const u64 { return &p.b; }

pub fn works(` + strings.Replace(many(12), "_", "first", 1) + `) u8 { return first; }
pub export fn exported(n: u8) u8 { return n; }
`
	for _, c := range cases {
		source += "pub fn " + c.name + c.source + "\n"
	}
	dir, err := generateSource(t, source, options{})
	if err != nil {
		t.Fatal(err)
	}
	code := vetLibrary(t, dir)
	skips := map[string]string{}
	for line := range strings.Lines(code) {
		if rest, ok := strings.CutPrefix(line, "//   - "); ok {
			name, reason, _ := strings.Cut(strings.TrimSpace(rest), ": ")
			skips[name] = reason
		}
	}
	cases = append(cases, []struct{ name, source, want string }{
		{"inlined", "", "it is inline; remove inline, or add a pub fn that calls it"},
		{"missing", "", "it is missing on darwin/amd64; declare it on every platform, or use -platforms for those that have it"},
		{"extra", "", "only some platforms have it, such as darwin/amd64; declare it on every platform"},
	}...)
	for _, c := range cases {
		name := strings.Trim(c.name, `@"`)
		if got, ok := skips[name]; !ok || !strings.Contains(got, c.want) {
			t.Errorf("%s%s is skipped because %q, want %q", name, c.source, got, c.want)
		} else {
			checkSuggestion(t, name, got)
		}
		delete(skips, name)
	}
	if len(skips) > 0 {
		t.Errorf("these were skipped too: %q", skips)
	}
	var functions []string
	for line := range strings.Lines(code) {
		if rest, ok := strings.CutPrefix(line, "func "); ok && !strings.HasPrefix(rest, "zigoCopy") {
			functions = append(functions, strings.TrimSuffix(strings.TrimSpace(rest), " {"))
		}
	}
	want := []string{
		"AllocValues[T ~string | ~[]byte](arg0 T, arg1 []byte, arg2 *uint32, arg3 unsafe.Pointer, arg4 *AllocValuesArg4) ([]string, error)",
		"Anonymous(arg0 AnonymousArg0)",
		"Exported(n uint8) uint8",
		"IntoSame(p *IntoSameP) uintptr",
		"MakeHandle(arg0, arg1 *Copied) (uintptr, error)",
		"Works(first, arg1, arg2, arg3, arg4, arg5, arg6, arg7, arg8, arg9, arg10, arg11 uint8) uint8",
	}
	if !slices.Equal(functions, want) {
		t.Errorf("generated %q, want %q", functions, want)
	}
}

// Generated code must compile whatever things are called, and each error must
// have its own constant.
func TestFunctionNames(t *testing.T) {
	requireZigCompiler(t)
	const source = `
const builtin = @import("builtin");
pub fn errTaken() error{ Taken, taken, Panic, @"1", @"a b", @"_" }!void {}
pub const ErrStruct = extern struct { a: u32, b: u32 };
pub fn useStruct(v: ErrStruct) error{Struct}!ErrStruct { return v; }
pub fn panic_now(@"error": u8, err: u8, errors: u8, zigoR: u8, zigoArgs: u8, @"func": f32, @"type": u64, a_b: []const u8) !u64 {
    return @"error" + err + errors + zigoR + zigoArgs + @"type" + a_b.len + @as(u64, @intFromFloat(@"func"));
}
// Errors from any platform have constants.
pub fn platformErrors() (if (builtin.os.tag == .linux) error{Linux} else error{Darwin})!void {}
pub fn any() anyerror!void {}
pub fn longList() error{ A, B, C, D, E, F, G, H, I }!void {}
pub fn one() error{One}!void {}
pub const same = one;
pub fn pointerTo(n: *const u32) error{One}!*const u32 { return n; }
pub fn text(s: zigo.String, b: zigo.Bytes) error{One}!usize { return s.len + b.len; }
pub fn floats() error{One}!f64 { return 1; }
pub const Phase = enum(u8) { waiting, @"two words", @"1", done, Done, _ };
pub const PhaseDone = struct { a: u8 };
pub fn phases(_: Phase, _: PhaseDone, _: nested.Phase, _: *struct { a: []const u8 }) ?struct { a: ?struct { b: []const []const u8 } } { return null; }
const nested = struct { const Phase = enum(i8) { waiting = -1, _ }; };
// An extern struct has the same Go type for both kinds of function.
pub const Shared = extern struct { a: u32, b: f32, c: u32 };
pub fn sharedPub(s: Shared) Shared { return s; }
export fn shared_export(s: Shared) void { _ = s; }
// Fails, so zigo.go has an Error type, unless the library has its own.
%s
`
	for _, c := range []struct{ more, errorType string }{
		{"", "Error"},
		{"pub fn error_() void {}", "zig.Error"},
	} {
		dir, err := generateSource(t, strings.Replace(source, "%s", c.more, 1), options{})
		if err != nil {
			t.Fatal(err)
		}
		code := vetLibrary(t, dir)
		// gofmt aligns constants.
		code = strings.Join(strings.Fields(code), " ")
		for _, want := range []string{
			"func ErrTaken() error {",
			"ErrTaken_ = " + c.errorType + `("Taken")`,
			"ErrTaken__ = " + c.errorType + `("taken")`,
			"ErrStruct_ = " + c.errorType + `("Struct")`,
			"type ErrStruct struct {",
			"func UseStruct(v ErrStruct) (ErrStruct, error) {",
			"func PanicNow[T ~string | ~[]byte](error, err, errors, zigoR_, zigoArgs_ uint8, func_ float32, type_ uint64, aB T) (uint64, error) {",
			"ErrLinux = ", "ErrDarwin = ", "ErrPanic = ", "Err1 = ", "ErrI = ",
			"// PlatformErrors calls the Zig function platformErrors. It can return // ErrDarwin or ErrLinux. func",
			"// Any calls the Zig function any. func Any() error {",
			"// LongList calls the Zig function longList. func",
			"// One calls the Zig function one. It can return ErrOne. func",
			"// Same calls the Zig function same. It can return ErrOne. func",
			"func PointerTo(n *uint32) (uintptr, error) {",
			"func Text[T ~string | ~[]byte](s T, b []byte) (uint, error) {",
			"type Phase uint8",
			"PhaseWaiting Phase = 0", "Phase1 Phase = 2", "PhaseDone_ Phase = 3", "PhaseDone__ Phase = 4",
			"type PhaseDone struct", "type NestedPhase int8", "NestedPhaseWaiting NestedPhase = -1",
			"func Phases(arg0 Phase, arg1 PhaseDone, arg2 NestedPhase, arg3 *PhasesArg3) (PhasesResult, bool) {",
			"type PhasesResult struct { A *PhasesResultA }",
			"type PhasesResultA struct { B []string }",
			"func SharedPub(s Shared) Shared {", "func SharedExport(s Shared) {",
			"func Floats() (float64, error) {",
			// One of its errors has no constant, so a list would be wrong.
			"// ErrTaken calls the Zig function errTaken. func",
		} {
			if !strings.Contains(code, want) {
				t.Errorf("the generated code lacks %q", want)
			}
		}
		if strings.Contains(code, "a b") {
			t.Error("an error whose name is not valid in Go has a constant")
		}
	}
}

func TestFunctionErrors(t *testing.T) {
	requireZigCompiler(t)
	for _, c := range []struct{ source, want string }{
		{"pub fn f() void {}\nexport fn F() void {}", "both become Go function F"},
		{"pub fn a_b() void {}\npub fn aB() void {}", "both become Go function AB"},
		{"export fn zigo_function_mine() void {}", "are for pub functions"},
		{"pub fn f() void { const x: u8 = 300; _ = x; }", "cannot represent integer value '300'"},
		// Zig's linker for macOS crashes on an empty library, so zigo must stop
		// before it links one.
		{"pub fn f(_: anytype) void {}", "mark them with `pub`. It skipped:\nf: it is generic; add a pub fn"},
		{"fn f() void {}", "mark them with `pub`"},
	} {
		if _, err := generateSource(t, c.source, options{}); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s\ngives %v, want %q", c.source, err, c.want)
		}
	}
}

// Options that change which functions there are, how they are built, or where
// their parameters' names come from.
func TestFunctionOptions(t *testing.T) {
	requireZigCompiler(t)
	const source = `
pub fn lib_first(path: []const u8) !void { if (path.len == 0) return error.Empty; }
pub fn other(_: anytype) void {}
pub fn another() error{Another}!void {}
pub fn lib_loop(count: u32) u32 {
    var total: u32 = 0;
    for (0..count) |i| total +%= @as(u32, @truncate(i)) *% total +% 1;
    return total;
}
`
	for _, o := range []options{
		{exportPrefix: "lib_", trim: "lib_", fast: []string{"lib_l*"}},
		{exportPrefix: "lib_", trim: "lib_", fast: []string{"lib_loop"}, optimize: "Debug"},
		{exportPrefix: "lib_", trim: "lib_", fast: []string{"lib_loop"}, optimize: "ReleaseFast"},
		{exportPrefix: "lib_", trim: "lib_", fast: []string{"lib_loop"}, optimize: "Debug", platforms: []target{linuxARM64}},
		{exportPrefix: "lib_", trim: "lib_", fast: []string{"lib_loop"}, platforms: []target{darwinAMD64}},
		{exportPrefix: "lib_", trim: "lib_", fast: []string{"lib_loop"}, optimize: "Debug", platforms: []target{darwinARM64}},
	} {
		dir, err := generateSource(t, source, o)
		if err != nil {
			t.Errorf("%+v: %v", o, err)
			continue
		}
		code := vetLibrary(t, dir)
		for _, want := range []string{"func First[T ~string | ~[]byte](path T) error {", "func Loop(count uint32) uint32 {", "zigoLib.Fast1(__zigo__.Fn_lib_loop"} {
			if !strings.Contains(code, want) {
				t.Errorf("%+v: the generated code lacks %q", o, want)
			}
		}
		for _, unwanted := range []string{"other", "nother"} {
			if strings.Contains(code, unwanted) {
				t.Errorf("%+v: the generated code has %q, which -export leaves out", o, unwanted)
			}
		}
		images, err := filepath.Glob(filepath.Join(dir, "__zigo__", "*.zigo"))
		if err != nil || len(images) == 0 {
			t.Fatalf("no images: %v", err)
		}
		for _, image := range images {
			data, err := os.ReadFile(image)
			if err != nil {
				t.Fatal(err)
			}
			for _, unwanted := range []string{"function\x00lib_first", sourcePrefix} {
				if strings.Contains(string(data), unwanted) {
					t.Errorf("%+v: %s has %q", o, filepath.Base(image), unwanted)
				}
			}
		}
	}
}

// Libraries only have the runtime's error type if their functions can fail.
func TestFunctionsWithoutErrors(t *testing.T) {
	requireZigCompiler(t)
	dir, err := generateSource(t, "pub fn f(text: []const u8) usize { return text.len; }", options{})
	if err != nil {
		t.Fatal(err)
	}
	if code := vetLibrary(t, dir); strings.Contains(code, "Error") {
		t.Errorf("the generated code has errors:\n%s", code)
	}
	for _, name := range []string{"error.go", "rows.go"} {
		if _, err := os.Stat(filepath.Join(dir, "__zigo__", "zig", name)); !os.IsNotExist(err) {
			t.Errorf("the runtime has %s: %v", name, err)
		}
	}
}

// Zig's own code generator once left other data between functions in Debug
// builds for amd64. Some looked like an instruction that uses the thread
// pointer, so zigo stopped. Whether it did depended on where the data was, so
// this checks that there is only padding.
func TestDebugPadding(t *testing.T) {
	requireZigCompiler(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "lib.zig")
	source := `pub fn sum(text: []const u8) !u64 {
    var total: u64 = 0;
    for (text) |c| total += try @import("std").fmt.charToDigit(c, 10);
    return total;
}
`
	if err := os.WriteFile(file, []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	lib, err := buildLibrary(file, options{optimize: "Debug", platforms: []target{linuxAMD64}}, false)
	if err != nil {
		t.Fatal(err)
	}
	img := lib.images[linuxAMD64.String()]
	checked := 0
	for _, s := range img.segments {
		if !s.executable {
			continue
		}
		code, ok := img.dataAt(s.start, uint64(s.size))
		if !ok {
			t.Fatal("the code is not in the image")
		}
		code = slices.Clone(code)
		for _, f := range img.functions {
			if f.start >= s.start && f.end <= s.start+uint64(len(code)) {
				clear(code[f.start-s.start : f.end-s.start])
				checked++
			}
		}
		for i, b := range code {
			if b != 0 && b != 0xcc { // int3.
				t.Fatalf("there is %#x at %#x, which is not in a function", b, s.start+uint64(i))
			}
		}
	}
	if checked < 10 {
		t.Errorf("found only %d functions", checked)
	}
}

// Generated code once imported packages that it did not use, or declared a
// variable that it did not. Each of these libraries needs different ones.
func TestFunctionImports(t *testing.T) {
	requireZigCompiler(t)
	const types = "const std = @import(\"std\");\npub const Text = struct { a: bool, text: []const u8 };\n" +
		"pub const Numbers = struct { a: bool, list: []const u32, number: ?u32 };\npub const Color = enum { red };\n"
	for _, source := range []string{
		"pub fn f() void {}",
		"pub fn f(n: u32) !u32 { return if (n == 0) error.Zero else n; }",
		"pub fn f(n: u32) !void { if (n == 0) return error.Zero; }",
		"pub fn f(n: f32) f64 { return n; }",
		"pub fn f() !f64 { return error.None; }",
		"pub fn f(c: Color) Color { return c; }",
		"pub fn f(s: []const u8) usize { return s.len; }",
		"pub fn f() []const u8 { return \"\"; }",
		"pub fn f() []const u32 { return &.{}; }",
		"pub fn f(_: std.mem.Allocator) void {}",
		// Only reads these, so it copies nothing back.
		"pub fn f(_: []const Text) void {}",
		// Copies strings, or only slices and pointers.
		"pub fn f(_: *Text) void {}",
		"pub fn f(_: *Numbers) void {}",
		"pub fn f() Numbers { return .{ .a = true, .list = &.{}, .number = null }; }",
		"pub fn f(v: *struct { a: u8, b: u64 }) void { v.a = 1; }",
	} {
		dir := t.TempDir()
		for name, data := range map[string]string{"go.mod": "module example.com/lib\n\ngo 1.26\n", "lib.zig": types + source + "\n"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		o := options{optimize: "ReleaseSafe", platforms: []target{linuxARM64}}
		if err := generate(filepath.Join(dir, "lib.zig"), dir, "lib", o, false); err != nil {
			t.Errorf("%s: %v", source, err)
			continue
		}
		cmd := exec.Command("go", "vet", ".")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH=arm64", "CGO_ENABLED=0", "GOWORK=off")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%s: %v\n%s", source, err, out)
		}
	}
}

// A pointer to a function once stopped the whole library from building, as
// Zig does not allow most of those in C functions. No type that Zig allows in
// its own functions can do that: zigo must either support it or skip it.
func TestFunctionPointers(t *testing.T) {
	requireZigCompiler(t)
	source := `
const H = struct { p: ?*H };
const O = opaque {};
const U = union(enum) { a: u8, b: []const u8 };
fn ok() void {}
`
	signatures := []string{
		"(_: *const fn () void) void {}", "(_: ?*const fn (u8) void) void {}", "(_: *const *const fn () void) void {}",
		"() *const fn () void { return &ok; }", "() ?*const fn () void { return &ok; }",
		"() !*const fn () void { return error.A; }", "(_: [*]const *const fn () void) void {}",
		"(_: *const fn () callconv(.c) void) void {}", "(_: *align(16) const fn () void) void {}",
		"(_: *[]const u8) void {}", "(_: *const ?u32) void {}", "(_: *anyerror) void {}", "(_: *error{A}!u8) void {}",
		"(_: *void) void {}", "(_: *u0) void {}", "(_: *const U) void {}", "(_: *O) void {}", "(_: ?*O) void {}",
		"(_: *[4]u8) void {}", "(_: *const [4:0]u8) void {}", "(_: [*:0]const u8) void {}", "(_: ?[*:0]const u8) void {}",
		"(_: [*c]const u8) void {}", "(_: *volatile u32) void {}", "(_: *align(1) u64) void {}", "(_: *allowzero u32) void {}",
		"(_: *@Vector(4, f32)) void {}", "(_: **H) void {}", "(_: ***H) void {}", "(_: *std.Io.Writer) void {}",
		"(_: *const struct { u8, u8 }) void {}", "(_: *u128) void {}", "(_: *f16) void {}", "() *H { unreachable; }",
		"() ?*void { return null; }", "() [*]H { unreachable; }", "() !?*O { return null; }",
		"(_: std.mem.Allocator, _: std.mem.Allocator) void {}",
		"(_: extern struct { f: *const fn () callconv(.c) void }) void {}",
	}
	for i, signature := range signatures {
		source += fmt.Sprintf("pub fn test%d%s\n", i, signature)
	}
	dir, err := generateSource(t, source, options{})
	if err != nil {
		t.Fatal(err)
	}
	code := vetLibrary(t, dir)
	for i, signature := range signatures {
		if name := fmt.Sprintf("Test%d(", i); !strings.Contains(code, "func "+name) && !strings.Contains(code, fmt.Sprintf("//   - test%d: ", i)) {
			t.Errorf("%s has no Go function, and is not skipped", signature)
		}
	}
	for _, want := range []string{"func Test0(arg0 unsafe.Pointer) {", "func Test3() uintptr {", "func Test5() (uintptr, error) {"} {
		if !strings.Contains(code, want) {
			t.Errorf("the generated code lacks %q", want)
		}
	}
}

// checkSuggestion checks that the reason why zigo skipped a function says
// what to do instead, after a semicolon or a full stop, as every reason must.
func checkSuggestion(t *testing.T, name, reason string) {
	t.Helper()
	if !strings.Contains(reason, "; ") && !strings.Contains(reason, ". ") {
		t.Errorf("%s is skipped because %q, which does not say what to do instead", name, reason)
	}
}

// Every function that the examples and test libraries skip has a reason
// that says what to do instead.
func TestSkipReasonsSuggest(t *testing.T) {
	count := 0
	for _, dir := range libraryDirs(t) {
		for _, pattern := range []string{"zigo.go", filepath.Join("*", "zigo.go")} {
			files, err := filepath.Glob(filepath.Join(dir, pattern))
			if err != nil {
				t.Fatal(err)
			}
			for _, file := range files {
				data, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				for line := range strings.Lines(string(data)) {
					if rest, ok := strings.CutPrefix(line, "//   - "); ok {
						name, reason, _ := strings.Cut(strings.TrimSpace(rest), ": ")
						checkSuggestion(t, file+": "+name, reason)
						count++
					}
				}
			}
		}
	}
	if count == 0 {
		t.Error("no skipped functions found")
	}
}
