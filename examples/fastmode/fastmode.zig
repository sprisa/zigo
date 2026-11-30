//! Ground truth for zigo's boundedness analysis, which picks the functions
//! that run on the fast path. Each function's name states the truth:
//!
//!   - bounded_*: runs a bounded number of instructions. The analysis must
//!     prove it; a failure means the analysis lost precision.
//!   - unbounded_*: can loop, block, recurse or run without limit. The
//!     analysis must never call it bounded: that would be a false positive,
//!     and the fast path could hold up the Go runtime.
//!   - maybe_*: bounded, but beyond what the analysis proves today, such as
//!     jump tables and copies through memcpy. Known false negatives.
//!
//! Functions call noinline helpers so the compiler keeps the calls.
const std = @import("std");
const zigo = @import("zigo");
const linux = std.os.linux;

const Pair = extern struct { a: u64, b: u64 };

// Bounded.

export fn bounded_add(a: u64, b: u64) u64 {
    return a +% b;
}

export fn bounded_select(flag: bool, a: u64, b: u64) u64 {
    return if (flag) a else b +% 1;
}

export fn bounded_getter(p: *const Pair) u64 {
    return p.b;
}

export fn bounded_setter(p: *Pair, v: u64) void {
    p.a = v;
    p.b = v +% 2;
}

export fn bounded_branches(x: u64) u64 {
    if (x < 10) return x *% 3;
    if (x < 100) return x ^ 0x55;
    if (x < 1000) return x >> 2;
    return x +% 7;
}

noinline fn helperDouble(x: u64) u64 {
    return x *% 2 +% 1;
}

noinline fn helperTriple(x: u64) u64 {
    return helperDouble(x) *% 3;
}

export fn bounded_call_chain(x: u64) u64 {
    return helperTriple(x) +% helperDouble(x);
}

/// Tail calls need matching calling conventions, and noinline is part of a
/// function type; .always_tail keeps the call anyway.
fn helperDoubleC(x: u64) callconv(.c) u64 {
    return x *% 2 +% 3;
}

export fn bounded_tail_call(x: u64) u64 {
    return @call(.always_tail, helperDoubleC, .{x +% 5});
}

export fn bounded_unrolled(x: u64) u64 {
    var total: u64 = 0;
    inline for (.{ 3, 5, 7, 11 }) |k| total +%= x *% k;
    return total;
}

export fn bounded_vector(a: u32, b: u32) u32 {
    const va: @Vector(4, u32) = .{ a, a +% 1, a +% 2, a +% 3 };
    const vb: @Vector(4, u32) = @splat(b);
    return @reduce(.Add, va *% vb);
}

/// Panics, through a bounds check, for index >= 4.
export fn bounded_index_checked(index: usize) u8 {
    const values = [_]u8{ 2, 4, 6, 8 };
    return values[index];
}

/// Panics, through an overflow check, if a + b overflows.
export fn bounded_overflow_checked(a: u64, b: u64) u64 {
    return a + b;
}

/// Panics, through a null check, for null.
export fn bounded_unwrap(p: ?*const u64) u64 {
    return p.?.* +% 9;
}

export fn bounded_atomic_load(p: *const u64) u64 {
    return @atomicLoad(u64, p, .acquire);
}

export fn bounded_atomic_store(p: *u64, v: u64) void {
    @atomicStore(u64, p, v, .release);
}

// Unbounded.

export fn unbounded_count_loop(n: u64) u64 {
    var i: u64 = 0;
    var x: u64 = 1;
    while (i < n) : (i += 1) x = x *% 6364136223846793005 +% 1;
    return x;
}

export fn unbounded_sum_slice(values: zigo.Slice(u32)) u64 {
    var total: u64 = 0;
    for (values.slice()) |v| total += v;
    return total;
}

noinline fn recurse(n: u64) u64 {
    if (n == 0) return 1;
    return recurse(n - 1) +% n;
}

/// Recursive in Zig, but LLVM turns it into the closed form n(n+1)/2 + 1:
/// the analysis judges the machine code, which is bounded.
export fn bounded_folded_recursion(n: u64) u64 {
    return recurse(n);
}

pub const Node = extern struct {
    value: u64,
    next: ?*const Node,
};

noinline fn listSum(node: ?*const Node) u64 {
    const n = node orelse return 0;
    return n.value +% listSum(n.next);
}

/// Runs as long as the list: recursion, or a loop if the compiler turns it
/// into one.
export fn unbounded_recursion(head: ?*const Node) u64 {
    return listSum(head);
}

noinline fn isEven(n: u64) bool {
    return if (n == 0) true else isOdd(n - 1);
}

noinline fn isOdd(n: u64) bool {
    return if (n == 0) false else isEven(n - 1);
}

export fn unbounded_mutual_recursion(n: u64) bool {
    return isEven(n);
}

export fn unbounded_memcpy(dst: zigo.Bytes, src: zigo.Bytes) void {
    const n = @min(dst.len, src.len);
    @memcpy(dst.slice()[0..n], src.slice()[0..n]);
}

export fn unbounded_memset(dst: zigo.Bytes, v: u8) void {
    @memset(dst.slice(), v);
}

export fn unbounded_syscall() u64 {
    return @intCast(linux.getpid());
}

export fn unbounded_sleep(ns: u64) void {
    const ts: linux.timespec = .{ .sec = @intCast(ns / std.time.ns_per_s), .nsec = @intCast(ns % std.time.ns_per_s) };
    _ = linux.nanosleep(&ts, null);
}

export fn unbounded_fn_pointer(f: *const fn (u64) callconv(.c) u64, x: u64) u64 {
    return f(x);
}

export fn unbounded_page_allocator(size: usize) u64 {
    const block = std.heap.page_allocator.alloc(u8, @max(size, 1)) catch return 0;
    defer std.heap.page_allocator.free(block);
    block[0] = 1;
    return block.len;
}

export fn unbounded_cas_spin(p: *u64, v: u64) void {
    while (@cmpxchgWeak(u64, p, 0, v, .acq_rel, .monotonic) != null) {}
}

export fn unbounded_spin_until(p: *const u64) u64 {
    while (@atomicLoad(u64, p, .acquire) == 0) std.atomic.spinLoopHint();
    return @atomicLoad(u64, p, .acquire);
}

var lock_state: u32 = 0;
var counter: u64 = 0;

/// A lock that waits in the kernel, through the futex system call, like
/// std.Io.Mutex.
export fn unbounded_futex_lock() u64 {
    const FUTEX_WAIT_PRIVATE = 128;
    const FUTEX_WAKE_PRIVATE = 129;
    while (@cmpxchgWeak(u32, &lock_state, 0, 1, .acquire, .monotonic) != null) {
        _ = linux.syscall4(.futex, @intFromPtr(&lock_state), FUTEX_WAIT_PRIVATE, 1, 0);
    }
    counter += 1;
    const v = counter;
    @atomicStore(u32, &lock_state, 0, .release);
    _ = linux.syscall3(.futex, @intFromPtr(&lock_state), FUTEX_WAKE_PRIVATE, 1);
    return v;
}

noinline fn loopHelper(n: u64) u64 {
    var x: u64 = n;
    while (x > 1) x = if (x % 2 == 0) x / 2 else 3 * x + 1;
    return x;
}

export fn unbounded_calls_loop(n: u64) u64 {
    return loopHelper(n) +% 1;
}

fn loopHelperC(n: u64) callconv(.c) u64 {
    var x: u64 = n;
    while (x > 1) x = if (x % 2 == 0) x / 2 else 3 * x + 1;
    return x +% 2;
}

export fn unbounded_tail_calls_loop(n: u64) u64 {
    return @call(.always_tail, loopHelperC, .{n +% 1});
}

noinline fn spinForever() noreturn {
    while (true) std.atomic.spinLoopHint();
}

/// Never call with spin set: it loops forever.
export fn unbounded_noreturn_loop(spin: bool) u64 {
    if (spin) spinForever();
    return 1;
}

export fn unbounded_strlen(s: [*:0]const u8) usize {
    var n: usize = 0;
    while (s[n] != 0) n += 1;
    return n;
}

// Bounded, but not proven today.

export fn maybe_switch(x: u32) u32 {
    return switch (x) {
        0 => 17,
        1 => 23,
        2 => 31,
        3 => 47,
        4 => 59,
        5 => 61,
        6 => 73,
        7 => 89,
        else => 0,
    };
}

export fn maybe_atomic_add(p: *u64, v: u64) u64 {
    return @atomicRmw(u64, p, .Add, v, .monotonic);
}

export fn maybe_fixed_copy(dst: *[4096]u8, src: *const [4096]u8) void {
    dst.* = src.*;
}
