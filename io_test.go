package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Functions that have a std.Io have a context in Go, wherever the std.Io is.
func TestIOFunctions(t *testing.T) {
	requireZigCompiler(t)
	dir, err := generateSource(t, `const Io = std.Io;

// Its C function has no parameters, which once did not build.
pub fn only(_: Io) void {}
pub fn two(a: u32, _: Io, _: Io, ctx: u32, context: u32) u32 { return a + ctx + context; }
/// Waits.
pub fn wait(io: Io) Io.Cancelable!void { try io.checkCancel(); }
pub fn uncommented(io: Io) !?u32 { try io.checkCancel(); return null; }
pub fn other(_: Io, fail: bool) !void { if (fail) return error.Other; }
pub fn any(_: Io) anyerror!u32 { return 1; }
pub fn noIo() Io.Cancelable!void {}
pub fn many(a: u64, b: u64, c: u64, d: u64, e: u64, f: u64, g: u64, h: u64, i: u64, j: u64, k: u64, l: u64, _: Io) u64 {
    return a + b + c + d + e + f + g + h + i + j + k + l;
}
pub fn optional(_: ?Io) void {}
pub fn inStruct(_: struct { a: u32, io: Io }) void {}
pub fn returned(io: Io) Io { return io; }
`, options{})
	if err != nil {
		t.Fatal(err)
	}
	code := vetLibrary(t, dir)
	for _, want := range []string{
		"\t\"context\"\n",
		"func Only(ctx context.Context) {\n\t// Regular path: it has a std.Io, so it can wait.\n\tzigoLib.CallIO(ctx, __zigo__.Fn_only)\n}",
		"func Two(ctx context.Context, a, ctx_, context uint32) uint32 {",
		"// Waits.\n//\n// Wait can return ErrCanceled. If it is canceled because ctx ends, it\n// returns ctx.Err().\nfunc Wait(ctx context.Context) error {\n" +
			"\tif !zigoLib.Available() {\n\t\treturn zig.ErrUnsupported\n\t}\n\tif ctx.Err() != nil {\n\t\treturn ctx.Err()\n\t}\n",
		"// Uncommented calls the Zig function uncommented. It can return\n// ErrCanceled. If it is canceled because ctx ends, it returns ctx.Err().\n" +
			"func Uncommented(ctx context.Context) (uint32, bool, error) {",
		"\tif ctx.Err() != nil {\n\t\treturn zigoOut, false, ctx.Err()\n\t}\n",
		// It cannot say that it was canceled, so it is always called.
		"func Other(ctx context.Context, fail bool) error {\n\tif !zigoLib.Available() {\n\t\treturn zig.ErrUnsupported\n\t}\n\t// Regular",
		"func Any(ctx context.Context) (uint32, error) {\n\tvar zigoOut uint32\n\tif !zigoLib.Available() {\n\t\treturn zigoOut, zig.ErrUnsupported\n\t}\n\tif ctx.Err()",
		"func NoIo() error {\n\tif !zigoLib.Available() {\n\t\treturn zig.ErrUnsupported\n\t}\n\t// Fast",
		"func Many(ctx context.Context, a, b, c, d, e, f, g, h, i, j, k, l uint64) uint64 {",
		"//   - optional: parameter 1: std.Io is only supported as a parameter of its own; take it as one, rather than as part of another type or a result\n",
		"'s field io: std.Io is only supported as a parameter of its own; take it as one",
		"//   - returned: result: std.Io is only supported as a parameter of its own; take it as one",
	} {
		if !strings.Contains(code, want) {
			t.Errorf("the generated code lacks:\n%s", want)
		}
	}
	if t.Failed() {
		t.Log(code)
	}
}

// They can wait, so they are never fast calls, whatever the options say.
func TestIONotFast(t *testing.T) {
	requireZigCompiler(t)
	file := filepath.Join(t.TempDir(), "lib.zig")
	source := "pub fn withIo(_: @import(\"std\").Io) void {}\npub fn without() void {}\n"
	if err := os.WriteFile(file, []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, o := range []options{{mode: "auto"}, {mode: "fast"}, {fast: []string{"withIo"}}} {
		o.optimize, o.platforms = "ReleaseSafe", []target{linuxARM64}
		lib, err := buildLibrary(file, o, false)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range lib.exports {
			if got, want := e.fast(), e.function.name == "without"; got != want {
				t.Errorf("mode %q, fast %q: whether %s is fast is %v", o.mode, o.fast, e.function.name, got)
			}
		}
		warnings := strings.Join(lib.warnings, "\n")
		if want := o.fast != nil; strings.Contains(warnings, "withIo uses the regular path") != want {
			t.Errorf("mode %q, fast %q: the warnings are %q", o.mode, o.fast, warnings)
		}
	}
}

// Only libraries that need them have the files and constants for a std.Io.
func TestIORuntime(t *testing.T) {
	for _, io := range []bool{false, true} {
		files, err := runtimeFiles("0.17.1", features{io: io, threadLocals: true}, layout{stackSize: defaultStackSize})
		if err != nil {
			t.Fatal(err)
		}
		for name, data := range files {
			if !io && (strings.HasPrefix(name, "io") || strings.Contains(string(data), "ioTaskAt")) {
				t.Errorf("without a std.Io, the runtime has %s", name)
			}
		}
		for _, name := range []string{"io.go", "io_native.go", "io_amd64.s", "io_arm64.s", "io_tasks_native.go", "io_threadlocals_linux_arm64.s"} {
			if files[name] == nil && io {
				t.Errorf("with a std.Io, the runtime has no %s", name)
			}
		}
	}
}

const threadLocalsIO = `const Io = std.Io;

threadlocal var number: u64 = 5;
threadlocal var numbers: [100]u64 = @splat(7);

/// Whether threadlocal variables keep their values while it waits, n times.
pub fn keeps(io: Io, value: u64, n: u32) bool {
    if (number != 5 or numbers[99] != 7) return false;
    number = value;
    @memset(&numbers, value + 1);
    for (0..n) |i| {
        io.sleep(.fromNanoseconds(@as(u64, if (i % 10 == 0) 1000 else 0)), .awake) catch return false;
        if (number != value + i or numbers[99] != value + 1) return false;
        number += 1;
    }
    return true;
}

/// Works for a while, between waits.
pub fn works(io: Io, n: u32) bool {
    number = 6;
    for (0..n) |_| {
        for (0..50_000) |i| std.mem.doNotOptimizeAway(i);
        if (number != 6) return false;
        io.sleep(.zero, .awake) catch return false;
    }
    return number == 6;
}

fn task(io: Io, value: u64, ok: *std.atomic.Value(bool)) void {
    if (!keeps(io, value, 20)) ok.store(false, .monotonic);
}

/// Whether each task has its own threadlocal variables, with their initial
/// values, and so does this one.
pub fn tasksKeep(io: Io, value: u64) Io.ConcurrentError!bool {
    number = value;
    var ok: std.atomic.Value(bool) = .init(true);
    var group: Io.Group = .init;
    for (0..8) |i| try group.concurrent(io, task, .{ io, value + i, &ok });
    group.await(io) catch return false;
    return ok.load(.monotonic) and number == value;
}

pub fn panics(io: Io) void {
    io.sleep(.fromNanoseconds(1000), .awake) catch {};
    number += 1;
    if (number == 6) @panic("after a sleep");
}
`

// This is for its own module.
const threadLocalsIOTest = `package lib

import (
	"context"
	"os"
	"runtime"
	"sync"
	"syscall"
	"testing"
)

// Go's signal handler must find the right goroutine while Zig runs.
func TestSignals(t *testing.T) {
	var wg, sending sync.WaitGroup
	stop := make(chan struct{})
	sending.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
				// Go uses this to preempt goroutines, and allows for others.
				syscall.Kill(os.Getpid(), syscall.SIGURG)
			}
		}
	})
	for range 2 * runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			// Most of the time is after calls continue, and then before.
			if !Works(context.Background(), 500) {
				t.Error("a threadlocal variable changed")
			}
			for range 500 {
				if !Works(context.Background(), 1) {
					t.Error("a threadlocal variable changed")
				}
			}
		})
	}
	wg.Wait()
	close(stop)
	sending.Wait()
}

func Test(t *testing.T) {
	var wg, busy sync.WaitGroup
	stop := make(chan struct{})
	for range 2 {
		busy.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					runtime.GC()
				}
			}
		})
	}
	for i := range uint64(64) {
		wg.Go(func() {
			for j := range uint64(20) {
				if !Keeps(context.Background(), i*1000+j, 100) {
					t.Error("a threadlocal variable changed")
				}
				if ok, err := TasksKeep(context.Background(), i*1000+j); !ok || err != nil {
					t.Errorf("in tasks, a threadlocal variable changed: %v", err)
				}
				func() {
					defer func() {
						if p, _ := recover().(*Panic); p == nil || p.Message != "after a sleep" {
							t.Errorf("recovered %v", p)
						}
					}()
					Panics(context.Background())
				}()
			}
		})
	}
	wg.Wait()
	close(stop)
	busy.Wait()
}
`

// This is for Linux, where calls can block signals.
const threadLocalsIOLinuxTest = `package lib

import (
	"context"
	"runtime"
	"syscall"
	"testing"
	"unsafe"
)

func blockedSignals(t *testing.T) (mask uint64) {
	if _, _, err := syscall.RawSyscall6(syscall.SYS_RT_SIGPROCMASK, 0, 0, uintptr(unsafe.Pointer(&mask)), 8, 0, 0); err != 0 {
		t.Fatal(err)
	}
	return mask
}

// A call must block the same signals afterwards as before.
func TestSignalsAfter(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	before := blockedSignals(t)
	check := func(name string) {
		if after := blockedSignals(t); after != before {
			t.Errorf("after a call that %s, the blocked signals are %#x, not %#x", name, after, before)
		}
	}
	Keeps(context.Background(), 1000, 0)
	check("does not wait")
	Keeps(context.Background(), 1000, 20)
	check("waits")
	func() {
		defer func() { recover() }()
		Panics(context.Background())
	}()
	check("panics")
}
`

// A call can continue on another thread, with the same threadlocal variables.
func TestIOThreadLocals(t *testing.T) {
	requireZigCompiler(t)
	_, err := generateSource(t, threadLocalsIO, options{platforms: []target{linuxAMD64}})
	if err == nil || !strings.Contains(err.Error(), "linux/amd64: zigo does not support threadlocal variables in libraries with functions that have a std.Io") {
		t.Errorf("generating it for linux/amd64 returned %v", err)
	}
	platforms := []target{linuxARM64, darwinAMD64, darwinARM64}
	dir, err := generateSource(t, threadLocalsIO, options{platforms: platforms})
	if err != nil {
		t.Fatal(err)
	}
	vetLibrary(t, dir)
	for name, test := range map[string]string{"lib_test.go": threadLocalsIOTest, "lib_linux_test.go": threadLocalsIOLinuxTest} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(test), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if runtime.GOOS+"/"+runtime.GOARCH == linuxAMD64.String() {
		t.Skip("it is not built for this platform")
	}
	testLibrary(t, dir)
}

// testLibrary runs the tests of a library that was generated in dir.
func testLibrary(t *testing.T, dir string) {
	t.Helper()
	// With the race detector, the program uses cgo.
	tests := map[string][]string{"CGO_ENABLED=0": {"test", "-count=1", "."}}
	if _, err := exec.LookPath("cc"); err == nil {
		tests["CGO_ENABLED=1"] = []string{"test", "-race", "-count=1", "."}
	}
	for env, args := range tests {
		cmd := exec.Command("go", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), env, "GOWORK=off")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("with %s: %v\n%s", env, err, out)
		}
	}
}

// This is for the library's copy of the runtime.
const noStacksHook = `package zig

// WithStacks calls f with only n stacks that l can use, and no memory for
// others.
func WithStacks(l *Library, n int, f func()) {
	p := l.stacks
	p.setup = func(*stack) { panic("there is no memory") }
	defer func() { p.setup = nil }()
	var all []*stack
	for s := p.getOrNil(); s != nil; s = p.getOrNil() {
		all = append(all, s)
	}
	for i := range spares {
		if s := spares[i].swap(nil); s != nil {
			all = append(all, s)
		}
	}
	p.mu.Lock()
	p.free = append(p.free, all[:n]...)
	p.mu.Unlock()
	f()
	for _, s := range all[n:] {
		p.put(s)
	}
}
`

const noStacksTest = `package lib

import (
	"context"
	"errors"
	"testing"

	"example.com/lib/__zigo__/zig"
)

func Test(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	if n, err := Start(ctx, 2); n != 2 || err != nil {
		t.Fatalf("with stacks, Start = %d, %v", n, err)
	}
	cancel()
	for name, ctx := range map[string]context.Context{"": context.Background(), ", when canceled": ctx} {
		zig.WithStacks(zigoLib, 1, func() {
			if n := StartProtected(ctx, 4); n != 4 {
				t.Errorf("without stacks%s, async ran %d functions", name, n)
			}
		})
	}
	zig.WithStacks(zigoLib, 1, func() {
		if n, err := Start(context.Background(), 4); n != 0 || !errors.Is(err, ErrConcurrencyUnavailable) {
			t.Errorf("without stacks, Start = %d, %v", n, err)
		}
		if err := StartFuture(context.Background()); !errors.Is(err, ErrConcurrencyUnavailable) {
			t.Errorf("without stacks, StartFuture returned %v", err)
		}
	})
	// It works again afterwards.
	if n, err := Start(context.Background(), 4); n != 4 || err != nil {
		t.Errorf("with stacks again, Start = %d, %v", n, err)
	}
}

func TestStackSize(t *testing.T) {
	if _, err := Deep(context.Background(), 7500<<10); err != nil {
		t.Error(err)
	}
}
`

// If there is no memory for a task's stack, concurrent returns an error, and
// async runs its function anyway, which can be for cleaning up. Otherwise,
// its stack is as large as -stack says.
func TestTaskStacks(t *testing.T) {
	requireZigCompiler(t)
	dir, err := generateSource(t, `const Io = std.Io;
const Counter = std.atomic.Value(u32);

fn add(io: Io, n: *Counter) Io.Cancelable!void {
    try io.checkCancel();
    _ = n.fetchAdd(1, .monotonic);
}

pub fn start(io: Io, count: u32) !u32 {
    var n: Counter = .init(0);
    var group: Io.Group = .init;
    defer group.cancel(io);
    for (0..count) |_| try group.concurrent(io, add, .{ io, &n });
    try group.await(io);
    return n.load(.monotonic);
}

pub fn startFuture(io: Io) !void {
    var n: Counter = .init(0);
    var future = try io.concurrent(add, .{ io, &n });
    try future.await(io);
}

pub fn startProtected(io: Io, count: u32) u32 {
    const old = io.swapCancelProtection(.blocked);
    defer _ = io.swapCancelProtection(old);
    var n: Counter = .init(0);
    var group: Io.Group = .init;
    for (0..count) |_| group.async(io, add, .{ io, &n });
    group.await(io) catch return 1000;
    return n.load(.monotonic);
}

fn use(n: usize) u64 {
    var buffer: [4096]u8 = undefined;
    @memset(&buffer, @truncate(n));
    std.mem.doNotOptimizeAway(&buffer);
    return if (n <= buffer.len) buffer[0] else use(n - buffer.len) + buffer[1];
}

pub fn deep(io: Io, bytes: usize) Io.ConcurrentError!u64 {
    var future = try io.concurrent(use, .{bytes});
    return future.await(io);
}
`, options{stackSize: 8 << 20})
	if err != nil {
		t.Fatal(err)
	}
	for name, source := range map[string]string{
		"lib_test.go": noStacksTest,
		filepath.Join(implDir, runtimeDir, "hook.go"): noStacksHook,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(source), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	testLibrary(t, dir)
}
