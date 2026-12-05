//! A library with libc and larger stacks than the other test libraries, and so a
//! different layout: see layout.go at the root of the repository. Its tests
//! run it in one program with them.
const std = @import("std");

extern fn abort() noreturn;
extern fn malloc(size: usize) ?[*]u8;
extern fn free(ptr: ?*anyopaque) void;
extern fn usleep(usec: c_uint) c_int;
extern fn sched_yield() c_int;
const on_linux = @import("builtin").os.tag == .linux;
/// Where errno is. This does not use std.c, which needs -lc.
const errno = @extern(*const fn () callconv(.c) *c_int, .{
    .name = if (on_linux) "__errno_location" else "__error",
});

/// Uses at least kib KiB of stack, and returns how many KiB apart the
/// outermost and innermost frames are.
export fn use_stack(kib: u32) u32 {
    var outer: [1024]u8 = undefined;
    return recurse(kib, &outer, @intFromPtr(&outer));
}

// Each frame passes its whole buffer on, so the compiler cannot make frames
// smaller, and uses its caller's after its own call returns, so it cannot
// turn the recursion into a loop.
noinline fn recurse(kib: u32, caller: *volatile [1024]u8, outermost: usize) u32 {
    var buf: [1024]u8 = undefined;
    const p: *volatile [1024]u8 = &buf;
    p[0] = @truncate(kib);
    const used = if (kib == 0) @as(u32, @intCast((outermost - @intFromPtr(&buf)) / 1024)) else recurse(kib - 1, p, outermost);
    caller[1023] = p[0];
    return used;
}

/// Checks that errno and malloc's memory stay this call's own while it
/// sleeps.
export fn keep_libc_state(value: c_int) bool {
    const p = malloc(100) orelse return false;
    defer free(p);
    @memset(p[0..100], @truncate(@as(c_uint, @bitCast(value))));
    for (0..20) |_| {
        errno().* = value;
        // On macOS, usleep sets errno even when it succeeds.
        const ok = if (on_linux) usleep(10) == 0 else sched_yield() == 0;
        if (ok and errno().* != value) return false;
    }
    return std.mem.allEqual(u8, p[0..100], @truncate(@as(c_uint, @bitCast(value))));
}

export fn divide(a: u64, b: u64) u64 {
    return a / b;
}

export fn call_abort() void {
    abort();
}
