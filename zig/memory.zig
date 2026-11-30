//! Faster versions of memory and string functions than Zig 0.17's, which
//! work a byte at a time. memcmp is a large part of comparing text, and
//! Zig's strcspn also finds the end of the whole string first, so searching
//! a long string repeatedly, as SQLite's LIKE does, takes quadratic time.
//!
//! zigo links this before compiler-rt and libc, whose versions are weak, so
//! these are used instead. They are weak too, so a library can have its own.
//!
//! zigo builds this with -fno-builtin: otherwise, the compiler could turn
//! the loops here into calls to the functions they are in.
const std = @import("std");

pub const panic = std.debug.no_panic;

comptime {
    for (.{
        .{ &memcmp, "memcmp" },
        .{ &memcmp, "bcmp" },
        .{ &strlen, "strlen" },
        .{ &memchr, "memchr" },
        .{ &strcspn, "strcspn" },
        .{ &strspn, "strspn" },
    }) |f| @export(f[0], .{ .name = f[1], .linkage = .weak, .visibility = .hidden });
}

fn load(comptime T: type, p: [*]const u8) T {
    return @as(*align(1) const T, @ptrCast(p)).*;
}

/// Orders two different words by their first byte in memory that differs.
inline fn order(comptime T: type, a: T, b: T) c_int {
    return if (std.mem.nativeToBig(T, a) < std.mem.nativeToBig(T, b)) -1 else 1;
}

fn memcmp(a: [*]const u8, b: [*]const u8, n: usize) callconv(.c) c_int {
    if (n >= 8) {
        var i: usize = 0;
        while (n - i >= 16) : (i += 16) {
            const a0 = load(u64, a + i);
            const b0 = load(u64, b + i);
            const a1 = load(u64, a + i + 8);
            const b1 = load(u64, b + i + 8);
            if (((a0 ^ b0) | (a1 ^ b1)) != 0) {
                return if (a0 != b0) order(u64, a0, b0) else order(u64, a1, b1);
            }
        }
        if (n - i >= 8) {
            const a0 = load(u64, a + i);
            const b0 = load(u64, b + i);
            if (a0 != b0) return order(u64, a0, b0);
        }
        // The last 8 bytes, some of which have already been compared.
        const a1 = load(u64, a + n - 8);
        const b1 = load(u64, b + n - 8);
        return if (a1 != b1) order(u64, a1, b1) else 0;
    }
    if (n >= 4) {
        const a0 = load(u32, a);
        const b0 = load(u32, b);
        if (a0 != b0) return order(u32, a0, b0);
        const a1 = load(u32, a + n - 4);
        const b1 = load(u32, b + n - 4);
        return if (a1 != b1) order(u32, a1, b1) else 0;
    }
    for (0..n) |i| {
        if (a[i] != b[i]) return @as(c_int, a[i]) - b[i];
    }
    return 0;
}

const block_size = 16;
const Block = @Vector(block_size, u8);
const Mask = u16; // A bit for each byte of a block.

inline fn splat(c: u8) Block {
    return @splat(c);
}

/// A bit for each byte of block that is zero, c1 or c2. Bit 0 is for the
/// first in memory.
inline fn matches(block: Block, c1: u8, c2: u8) Mask {
    const zero: Mask = @bitCast(block == splat(0));
    const first: Mask = @bitCast(block == splat(c1));
    const second: Mask = @bitCast(block == splat(c2));
    return zero | first | second;
}

/// Returns the index of the first byte of s that is zero, c1 or c2. It reads
/// aligned blocks, which can include bytes before s and after its end. They
/// are always in the same page as one that s does include.
inline fn scan(s: [*]const u8, c1: u8, c2: u8) usize {
    const start = @intFromPtr(s);
    var address = start & ~@as(usize, block_size - 1);
    var mask = matches(@as(*const Block, @ptrFromInt(address)).*, c1, c2);
    mask &= @as(Mask, std.math.maxInt(Mask)) << @intCast(start - address);
    while (mask == 0) {
        address += block_size;
        mask = matches(@as(*const Block, @ptrFromInt(address)).*, c1, c2);
    }
    return address + @ctz(mask) - start;
}

fn strlen(s: [*]const u8) callconv(.c) usize {
    return scan(s, 0, 0);
}

fn memchr(s: [*]const u8, value: c_int, n: usize) callconv(.c) ?[*]const u8 {
    const c: u8 = @truncate(@as(c_uint, @bitCast(value)));
    var i: usize = 0;
    while (n - i >= block_size) : (i += block_size) {
        const mask: Mask = @bitCast(load(Block, s + i) == splat(c));
        if (mask != 0) return s + i + @ctz(mask);
    }
    while (i < n) : (i += 1) {
        if (s[i] == c) return s + i;
    }
    return null;
}

/// A set of bytes.
const Set = struct {
    bits: [4]u64 = @splat(0),

    inline fn add(set: *Set, c: u8) void {
        set.bits[c >> 6] |= @as(u64, 1) << @intCast(c & 63);
    }

    inline fn has(set: *const Set, c: u8) bool {
        return (set.bits[c >> 6] >> @intCast(c & 63)) & 1 != 0;
    }
};

fn strcspn(s: [*]const u8, reject: [*]const u8) callconv(.c) usize {
    const c1 = reject[0];
    if (c1 == 0) return scan(s, 0, 0);
    const c2 = reject[1];
    if (c2 == 0) return scan(s, c1, c1);
    if (reject[2] == 0) return scan(s, c1, c2);
    var set: Set = .{};
    set.add(0);
    var i: usize = 0;
    while (reject[i] != 0) : (i += 1) set.add(reject[i]);
    i = 0;
    while (!set.has(s[i])) i += 1;
    return i;
}

fn strspn(s: [*]const u8, accept: [*]const u8) callconv(.c) usize {
    var set: Set = .{};
    var i: usize = 0;
    while (accept[i] != 0) : (i += 1) set.add(accept[i]);
    i = 0;
    while (set.has(s[i])) i += 1; // A zero is never in the set.
    return i;
}
