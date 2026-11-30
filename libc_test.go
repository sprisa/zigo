package main

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestPatchThreadPointer(t *testing.T) {
	l := layout{stackSize: defaultStackSize}
	const arm64 = "static inline uintptr_t __get_tp()\n{\n\tuintptr_t tp;\n\t__asm__ (\"mrs %0,tpidr_el0\" : \"=r\"(tp));\n\treturn tp;\n}\n"
	got, err := patchThreadPointer("aarch64", arm64, l)
	if err != nil || strings.Contains(got, "tpidr_el0") || !strings.Contains(got, "mov %0,sp") {
		t.Errorf("patching arm64's header: %v\n%s", err, got)
	}
	if !strings.Contains(got, "return (tp & -0x200000UL) + 0x1ff000UL;") {
		t.Errorf("the patch does not use the layout:\n%s", got)
	}
	if got, err := patchThreadPointer("aarch64", arm64, layout{stackSize: 8 << 20}); err != nil ||
		!strings.Contains(got, "return (tp & -0x1000000UL) + 0xfff000UL;") {
		t.Errorf("the patch for an 8 MiB stack does not use its layout: %v\n%s", err, got)
	}
	// A change to musl must stop the build, not produce a libc that uses
	// Go's thread pointer.
	for _, source := range []string{"", arm64 + arm64, strings.Replace(arm64, "mrs %0,", "mrs  %0,", 1)} {
		if _, err := patchThreadPointer("aarch64", source, l); err == nil {
			t.Errorf("patched an unexpected header:\n%s", source)
		}
	}
	if _, err := patchThreadPointer("riscv64", arm64, l); err == nil {
		t.Error("patched an unknown architecture")
	}
}

// The installed Zig's musl is the one zigo knows how to patch.
func TestInstalledMusl(t *testing.T) {
	requireZigCompiler(t)
	env, err := readZigEnv()
	if err != nil {
		t.Fatal(err)
	}
	for _, tg := range targets {
		header, err := os.ReadFile(filepath.Join(env.libDir, "libc", "musl", "arch", tg.zigArch, "pthread_arch.h"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := patchThreadPointer(tg.zigArch, string(header), layout{stackSize: defaultStackSize}); err != nil {
			t.Errorf("%s: %v", tg, err)
		}
	}
}

func TestOverlay(t *testing.T) {
	src, dst := t.TempDir(), filepath.Join(t.TempDir(), "overlay")
	for name, data := range map[string]string{"a/b/file": "old", "a/b/other": "other", "a/top": "top", "c/x": "x"} {
		path := filepath.Join(src, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := overlay(src, dst, filepath.Join("a", "b", "file"), []byte("new")); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"a/b/file": "new", "a/b/other": "other", "a/top": "top", "c/x": "x"} {
		if got, err := os.ReadFile(filepath.Join(dst, name)); err != nil || string(got) != want {
			t.Errorf("%s in the overlay: %q, %v; want %q", name, got, err, want)
		}
	}
	if got, err := os.ReadFile(filepath.Join(src, "a/b/file")); err != nil || string(got) != "old" {
		t.Errorf("the overlay changed the original file: %q, %v", got, err)
	}
}

func TestThreadPointerUses(t *testing.T) {
	word := func(ws ...uint32) []byte {
		var b []byte
		for _, w := range ws {
			b = binary.LittleEndian.AppendUint32(b, w)
		}
		return b
	}
	for _, c := range []struct {
		name, goarch string
		code         []byte
		want         []int
	}{
		{"mrs and msr tpidr_el0", "arm64", word(0xd503201f, 0xd53bd040, 0xd53bd05f, 0xd51bd041), []int{4, 8, 12}},
		{"mrs ctr_el0", "arm64", word(0xd53b0022), nil},
		{"mov rax, fs:[0]", "amd64", []byte{0x90, 0x64, 0x48, 0x8b, 0x04, 0x25, 0, 0, 0, 0}, []int{1}},
		{"stack protector", "amd64", []byte{0x64, 0x48, 0x8b, 0x04, 0x25, 0x28, 0, 0, 0, 0xc3}, []int{0}},
		{"cmp rax, fs:[0x28]", "amd64", []byte{0x64, 0x48, 0x3b, 0x04, 0x25, 0x28, 0, 0, 0}, []int{0}},
		// 0x64 inside an instruction is not a prefix.
		{"mov eax, 0x64646464", "amd64", []byte{0xb8, 0x64, 0x64, 0x64, 0x64, 0xc3}, nil},
		// Compilers pad with prefixes for other segments.
		{"cs nop", "amd64", []byte{0x66, 0x2e, 0x0f, 0x1f, 0x84, 0, 0, 0, 0, 0}, nil},
	} {
		got := threadPointerUses(c.code, c.goarch, func(int) int { return len(c.code) })
		if !slices.Equal(got, c.want) {
			t.Errorf("%s on %s: found uses at %v, want %v", c.name, c.goarch, got, c.want)
		}
	}
	// Data that looks like the start of an instruction must not hide the
	// next function's first one.
	code := []byte{0x48, 0xb8, 0x64, 0x48, 0x8b, 0x04, 0x25, 0, 0, 0, 0}
	got := threadPointerUses(code, "amd64", func(off int) int {
		if off < 2 {
			return 2
		}
		return len(code)
	})
	if !slices.Equal(got, []int{2}) {
		t.Errorf("after data: found uses at %v, want [2]", got)
	}
}

// buildSource builds a single-file library from source.
func buildSource(t *testing.T, source string, o options) (*library, error) {
	t.Helper()
	requireZigCompiler(t)
	file := filepath.Join(t.TempDir(), "lib.zig")
	if err := os.WriteFile(file, []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	if o.optimize == "" {
		o.optimize = "ReleaseSafe"
	}
	return buildLibrary(file, o, false)
}

func TestLibcDetection(t *testing.T) {
	for _, c := range []struct {
		name, source string
		want         []string
	}{
		{"not needed", "export fn add(a: u64, b: u64) u64 { return a +% b; }", nil},
		{"needed", `extern fn getenv([*:0]const u8) ?[*:0]const u8;
			export fn has_home() bool { return getenv("HOME") != null; }`, []string{"getenv"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			lib, err := buildSource(t, c.source, options{})
			if err != nil {
				t.Fatal(err)
			}
			for _, tg := range targets {
				img := lib.images[tg.String()]
				if !slices.Equal(img.libcFunctions, c.want) {
					t.Errorf("%s: uses %v from libc, want %v", tg, img.libcFunctions, c.want)
				}
				// On macOS, it is libSystem, which is never linked in.
				if linked := img.libcInit != 0 && img.threadInit != 0; linked != (c.want != nil && tg.goos == "linux") {
					t.Errorf("%s: libc linked: %v", tg, linked)
				}
				// libc must not bring in threadlocal variables, which Zig's
				// own malloc has: they slow down every call.
				if img.threadLocals != nil {
					t.Errorf("%s: the image has threadlocal variables", tg)
				}
			}
			// Regression test: libc's functions once became exports.
			if len(lib.exports) != 1 {
				t.Errorf("exports %+v, want only the library's own", lib.exports)
			}
		})
	}
}

func TestLibcErrors(t *testing.T) {
	for _, c := range []struct{ name, source, want string }{
		{"fork", `extern fn fork() c_int;
			export fn f() c_int { return fork(); }`, "fork starts a process"},
		{"sigaction", `extern fn sigaction(c_int, ?*const anyopaque, ?*anyopaque) c_int;
			export fn f() c_int { return sigaction(1, null, null); }`, "sigaction changes signal handling"},
		{"pthread_exit", `extern fn pthread_exit(?*anyopaque) noreturn;
			export fn f() void { pthread_exit(null); }`, "pthread_exit acts on threads"},
		{"undefined function", `extern fn no_such_function() c_int;
			export fn f() c_int { return no_such_function(); }`, "no_such_function"},
		{"thread pointer", `const builtin = @import("builtin");
			export fn f() usize {
			    return switch (builtin.cpu.arch) {
			        .aarch64 => asm volatile ("mrs %[r], tpidr_el0" : [r] "=r" (-> usize)),
			        .x86_64 => asm volatile ("mov %%fs:0, %[r]" : [r] "=r" (-> usize)),
			        else => unreachable,
			    };
			}`, "uses the thread pointer"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := buildSource(t, c.source, options{}); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("got error %v, want one containing %q", err, c.want)
			}
		})
	}
}

// pthread_create is allowed, since it fails cleanly, even though the code
// linked for it contains pthread_exit.
//
// Also a regression test: this library cannot panic, and Zig once left out
// zigo's panic code, which libc's abort needs.
func TestLibcAllowsPthreadCreate(t *testing.T) {
	_, err := buildSource(t, `extern fn pthread_create(*usize, ?*const anyopaque, *const fn (?*anyopaque) callconv(.c) ?*anyopaque, ?*anyopaque) c_int;
		fn run(arg: ?*anyopaque) callconv(.c) ?*anyopaque { return arg; }
		export fn f() c_int { var t: usize = 0; return pthread_create(&t, null, run, null); }`, options{})
	if err != nil {
		t.Error(err)
	}
}

// On Linux, libraries use zigo's faster memory functions instead of
// compiler-rt's and libc's, whether or not they have libc, unless they have
// their own. On macOS, libSystem's are already fast.
func TestMemoryFunctions(t *testing.T) {
	const use = `extern fn memcmp([*]const u8, [*]const u8, usize) c_int;
		export fn f(a: [*]const u8, b: [*]const u8, n: usize) c_int { return memcmp(a, b, n); }
		`
	for _, c := range []struct {
		name, source string
		want         []string
	}{
		{"without libc", use, []string{"memory.memcmp"}},
		{"with libc", use + `extern fn strcspn([*:0]const u8, [*:0]const u8) usize;
			extern fn getenv([*:0]const u8) ?[*:0]const u8;
			export fn g(s: [*:0]const u8) usize { return strcspn(getenv(s) orelse s, "ab"); }`,
			[]string{"memory.memcmp", "memory.strcspn"}},
		{"its own", `export fn memcmp(a: [*]const u8, b: [*]const u8, n: usize) c_int { return @intCast(a[0] +% b[0] +% n); }
			export fn f(a: [*]const u8, b: [*]const u8) bool {
				const p: *const fn ([*]const u8, [*]const u8, usize) callconv(.c) c_int = &memcmp;
				return @as(*const volatile @TypeOf(p), &p).*(a, b, 99) == 0;
			}`, []string{"lib.memcmp"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			lib, err := buildSource(t, c.source, options{optimize: "ReleaseFast"})
			if err != nil {
				t.Fatal(err)
			}
			for _, tg := range targets {
				var got []string
				for _, f := range lib.images[tg.String()].functions {
					if name := f.name[strings.LastIndex(f.name, ".")+1:]; name == "memcmp" || name == "strcspn" {
						got = append(got, f.name)
					}
				}
				slices.Sort(got)
				want := c.want
				if tg.goos == "darwin" && c.name != "its own" {
					want = nil
				}
				if !slices.Equal(got, want) {
					t.Errorf("%s: the image has %q, want %q", tg, got, want)
				}
			}
		})
	}
}
