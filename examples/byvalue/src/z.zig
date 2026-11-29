//! The functions in c.c, in Zig, and some with Zig's own types.
const std = @import("std");

const F1 = extern struct { x: f32 };
const F2 = extern struct { x: f32, y: f32 };
const F3 = extern struct { x: f32, y: f32, z: f32 };
const F4 = extern struct { x: f32, y: f32, z: f32, w: f32 };
const F5 = extern struct { a: [5]f32 };
const D1 = extern struct { x: f64 };
const D2 = extern struct { x: f64, y: f64 };
const D3 = extern struct { x: f64, y: f64, z: f64 };
const D4 = extern struct { a: [4]f64 };
const FD = extern struct { x: f32, y: f64 };
const DI = extern struct { x: f64, n: i64 };
const ID = extern struct { n: i64, x: f64 };
const FI = extern struct { x: f32, n: i32 };
const IFF = extern struct { n: i32, x: f32, y: f32 };
const I1 = extern struct { n: i32 };
const I2 = extern struct { n: i64, m: i64 };
const I3 = extern struct { n: i64, m: i64, k: i64 };
const Bytes3 = extern struct { a: [3]u8 };
const Bytes12 = extern struct { a: [12]u8 };
const Shorts5 = extern struct { a: [5]i16 };
const Big = extern struct { a: [9]i64 };
const Mixed = extern struct { a: u8, b: f64, c: u16, d: bool };
const Matrix = extern struct { a: [2][2]f32 };
const Nested = extern struct { a: F2, b: [1]F2 };
const Deep = extern struct { a: Mixed, b: I1, c: [2]Bytes3 };

const Number = extern union { d: f64, n: i64, f: [2]f32, nothing: void };
const Tagged = extern struct { tag: u32, value: Number };
const Floats = extern union { one: f32, two: [2]f32 };
const Large = extern union { d: f64, bytes: [24]u8 };
const Data = extern struct { data: [*]const u8, len: u32 };

fn Functions(comptime T: type) type {
    return struct {
        fn echo(a: i32, v: T, b: f64) callconv(.c) T {
            return if (a == -7 and b == 1.5) v else std.mem.zeroes(T);
        }

        fn late(a: i64, b: i8, c: i64, d: i64, e: i64, f: i64, g: i64, h: i64, i: f64, j: f32, k: f64, l: f64, m: f64, n: f64, o: f64, p: f64, v: T, q: i16, w: T, r: f32) callconv(.c) T {
            const ok = a == 1 and b == -2 and c == 3 and d == 4 and e == 5 and f == 6 and g == 7 and h == 8 and
                i == 1.5 and j == 2.5 and k == 3.5 and l == 4.5 and m == 5.5 and n == 6.5 and o == 7.5 and p == 8.5 and
                (q == 9 or q == -9) and r == 9.5;
            return if (!ok) std.mem.zeroes(T) else if (q == 9) v else w;
        }

        /// Zig's debug info does not have the types of results in memory, so
        /// zigo skips echo and late for some types.
        fn store(to: *T, v: T, q: i16, w: T, r: f64) callconv(.c) void {
            to.* = if (r != 1.5) std.mem.zeroes(T) else if (q == 9) v else w;
        }
    };
}

comptime {
    for (.{
        .{ F1, "F1" },
        .{ F2, "F2" },
        .{ F3, "F3" },
        .{ F4, "F4" },
        .{ F5, "F5" },
        .{ D1, "D1" },
        .{ D2, "D2" },
        .{ D3, "D3" },
        .{ D4, "D4" },
        .{ FD, "FD" },
        .{ DI, "DI" },
        .{ ID, "ID" },
        .{ FI, "FI" },
        .{ IFF, "IFF" },
        .{ I1, "I1" },
        .{ I2, "I2" },
        .{ I3, "I3" },
        .{ Bytes3, "Bytes3" },
        .{ Bytes12, "Bytes12" },
        .{ Shorts5, "Shorts5" },
        .{ Big, "Big" },
        .{ Mixed, "Mixed" },
        .{ Matrix, "Matrix" },
        .{ Nested, "Nested" },
        .{ Deep, "Deep" },
        .{ Tagged, "Tagged" },
        .{ Number, "Number" },
        .{ Floats, "Floats" },
        .{ Large, "Large" },
    }) |t| {
        @export(&Functions(t[0]).echo, .{ .name = "zig_echo_" ++ t[1] });
        @export(&Functions(t[0]).late, .{ .name = "zig_late_" ++ t[1] });
        @export(&Functions(t[0]).store, .{ .name = "zig_store_" ++ t[1] });
    }
}

/// Zig passes this as a u16.
const Flags = packed struct(u16) { low: u4, middle: u8, high: u4 };

export fn zig_flags(flags: Flags, scale: f32) Flags {
    return .{ .low = flags.high, .middle = @intFromFloat(@as(f32, @floatFromInt(flags.middle)) * scale), .high = flags.low };
}

export fn zig_flags_only(flags: Flags) Flags {
    return .{ .low = flags.high, .middle = flags.middle, .high = flags.low };
}

export fn zig_sum(a: Data, b: Data) i64 {
    var sum: i64 = 0;
    for (a.data[0..a.len]) |n| sum += n;
    for (b.data[0..b.len]) |n| sum += n;
    return sum;
}
