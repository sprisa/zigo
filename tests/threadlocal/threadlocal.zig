//! A library with threadlocal variables, for zigo's tests. Zig's
//! std.heap.smp_allocator keeps per-thread state in one, as does any code
//! that calls std.Thread.getCurrentId.
const std = @import("std");
const zigo = @import("zigo");

threadlocal var calls_this_call: u64 = 0;
threadlocal var initialized: u64 = 7;

/// Count calls in a threadlocal variable. Threadlocal values last for one
/// call, so this always returns 1.
export fn bump() u64 {
    calls_this_call += 1;
    return calls_this_call;
}

/// Return an initialized threadlocal variable, then change it.
export fn read_and_change() u64 {
    // Volatile, so the compiler reads the variable instead of assuming 7.
    const p: *volatile u64 = &initialized;
    const v = p.*;
    p.* = 99;
    return v;
}

/// Allocate and free n blocks with std.heap.smp_allocator, returning the sum
/// of their sizes.
export fn allocate(n: u64) u64 {
    const gpa = std.heap.smp_allocator;
    var total: u64 = 0;
    var i: u64 = 0;
    while (i < n) : (i += 1) {
        const size = 16 + (i * 37) % 4000;
        const block = gpa.alloc(u8, size) catch return 0;
        @memset(block, @truncate(i));
        total += block.len;
        gpa.free(block);
    }
    return total;
}

/// Write the current thread's ID, from std.Thread.getCurrentId, which
/// caches it in a threadlocal variable.
export fn thread_id() u64 {
    return std.Thread.getCurrentId();
}

/// Panic after touching threadlocal state.
export fn panic_with_threadlocal(code: u64) void {
    calls_this_call = code;
    std.debug.panic("threadlocal panic {d}", .{calls_this_call});
}

pub const Pair = struct { first: u64, second: u64, name: [8]u8 };

threadlocal var added: u64 = 100;

/// Returns a struct that depends on threadlocal state, which Go has on its
/// stack.
pub fn pair(n: u64) Pair {
    added += n;
    return .{ .first = n, .second = added, .name = @splat(@truncate(n)) };
}

/// The same, with more parameters than there are registers for.
pub fn manyPair(a: u64, b: u64, c: u64, d: u64, e: u64, f: u64, g: u64) Pair {
    return pair(a + b + c + d + e + f + g);
}

/// The same as pair, in a regular call.
pub fn slowPair(n: u64) error{Zero}!Pair {
    if (n == 0) return error.Zero;
    for (0..n) |_| {
        added += 1;
        std.mem.doNotOptimizeAway(&added);
    }
    return .{ .first = n, .second = added, .name = @splat(@truncate(n)) };
}
