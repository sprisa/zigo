//! zigo's basic example, and the subject of its tests.
const std = @import("std");
const zigo = @import("zigo");
const linux = std.os.linux;

export fn add(a: u64, b: u64) u64 {
    return a +% b;
}

/// add, called through zigo's fast path (-fast).
export fn add_fast(a: u64, b: u64) u64 {
    return a +% b;
}

/// An unused parameter: optimized builds' debug info can leave it out, so
/// zigo must not read signatures from them.
export fn second(unused: u64, x: u64) u64 {
    _ = unused;
    return x;
}

export fn negate(x: i32) i32 {
    return -%x;
}

export fn is_even(x: u64) bool {
    return x % 2 == 0;
}

export fn pick(flag: bool, if_true: u8, if_false: u8) u8 {
    return if (flag) if_true else if_false;
}

/// Count occurrences of a byte in a string.
export fn count_byte(s: zigo.String, byte: u8) usize {
    var n: usize = 0;
    for (s.slice()) |c| n += @intFromBool(c == byte);
    return n;
}

export fn sum_u32(values: zigo.Slice(u32)) u64 {
    var total: u64 = 0;
    for (values.slice()) |v| total += v;
    return total;
}

/// Fill buf with ascending bytes starting at first.
export fn fill(buf: zigo.Bytes, first: u8) void {
    for (buf.slice(), 0..) |*b, i| b.* = first +% @as(u8, @truncate(i));
}

/// Write a and b's quotient and remainder through pointers.
export fn div_mod(a: u64, b: u64, quotient: *u64, remainder: *u64) void {
    quotient.* = a / b; // Division by zero panics.
    remainder.* = a % b;
}

/// Six registers: three strings.
export fn total_len(a: zigo.String, b: zigo.String, c: zigo.String) usize {
    return a.len + b.len + c.len;
}

// Global state. Go calls Zig from many goroutines at once, so shared
// globals need atomics or locks.
var calls: u64 = 0; // Zero-initialized: .bss.
var multiplier: u64 = 3; // Initialized: .data.

export fn next_call() u64 {
    return @atomicRmw(u64, &calls, .Add, 1, .monotonic) + 1;
}

export fn set_multiplier(m: u64) void {
    @atomicStore(u64, &multiplier, m, .monotonic);
}

export fn scaled(x: u64) u64 {
    return x * @atomicLoad(u64, &multiplier, .monotonic);
}

/// Format with std.fmt, after building a list with std.ArrayList: both go
/// through vtables, tables of absolute function pointers.
export fn format_squares(out: zigo.Bytes, n: u64) usize {
    var storage: [4096]u8 = undefined;
    var fba = std.heap.FixedBufferAllocator.init(&storage);
    const gpa = fba.allocator();
    var squares: std.ArrayList(u64) = .empty;
    var i: u64 = 1;
    while (i <= n) : (i += 1) squares.append(gpa, i * i) catch return 0;
    var sum: u64 = 0;
    for (squares.items) |sq| sum += sq;
    const s = std.fmt.bufPrint(out.slice(), "sum of squares 1..{d} = {d}", .{ n, sum }) catch return 0;
    return s.len;
}

fn element(values: []const u8, index: usize) u8 {
    return values[index]; // Bounds-checked in safe builds.
}

/// Index a 3-element array: index >= 3 panics.
export fn lookup(index: usize) u8 {
    const values = [_]u8{ 10, 20, 30 };
    return element(&values, index) + 1;
}

/// Like lookup, through zigo's fast path (-fast). It adds 2, not 1, so
/// the compiler does not merge the two functions.
export fn lookup_fast(index: usize) u8 {
    const values = [_]u8{ 10, 20, 30 };
    return element(&values, index) + 2;
}

/// zigo calls this through an adapter, which a panic must pass.
export fn checked_sqrt(x: f64) f64 {
    if (x < 0) std.debug.panic("square root of {d}", .{x});
    return @sqrt(x);
}

export fn explicit_panic(code: u64) void {
    std.debug.panic("explicit panic with code {d}", .{code});
}

noinline fn recurse(depth: u64) u64 {
    var frame: [4096]u8 = undefined;
    frame[depth % frame.len] = @truncate(depth);
    std.mem.doNotOptimizeAway(&frame);
    if (depth == 0) return frame[0];
    return recurse(depth - 1) +% frame[1];
}

/// Recurse with 4 KiB frames; past about 250 levels it overflows the stack.
export fn deep(depth: u64) u64 {
    return recurse(depth);
}

/// Busy work, for long calls.
export fn spin(iterations: u64) u64 {
    var x: u64 = 0x9e3779b97f4a7c15;
    var i: u64 = 0;
    while (i < iterations) : (i += 1) {
        x ^= x << 13;
        x ^= x >> 7;
        x ^= x << 17;
        std.mem.doNotOptimizeAway(x);
    }
    return x;
}

/// Count the entries below path with raw Linux system calls, or return
/// -errno.
export fn count_entries(path: zigo.String) i64 {
    var buf: [4096]u8 = undefined;
    if (path.len >= buf.len) return -@as(i64, @intFromEnum(linux.E.NAMETOOLONG));
    @memcpy(buf[0..path.len], path.slice());
    buf[path.len] = 0;
    return countDir(&buf, path.len);
}

fn countDir(buf: *[4096]u8, len: usize) i64 {
    const rc = linux.open(@ptrCast(buf), .{ .DIRECTORY = true, .CLOEXEC = true }, 0);
    switch (linux.errno(rc)) {
        .SUCCESS => {},
        else => |e| return -@as(i64, @intFromEnum(e)),
    }
    const fd: linux.fd_t = @intCast(rc);
    defer _ = linux.close(fd);
    var dents: [8192]u8 align(8) = undefined;
    var total: i64 = 0;
    while (true) {
        const n = linux.getdents64(fd, &dents, dents.len);
        if (linux.errno(n) != .SUCCESS) return -@as(i64, @intFromEnum(linux.errno(n)));
        if (n == 0) return total;
        var off: usize = 0;
        while (off < n) {
            const entry: *align(1) linux.dirent64 = @ptrCast(&dents[off]);
            off += entry.reclen;
            const name = std.mem.sliceTo(@as([*:0]u8, @ptrCast(&entry.name)), 0);
            if (std.mem.eql(u8, name, ".") or std.mem.eql(u8, name, "..")) continue;
            total += 1;
            if (entry.type == linux.DT.DIR and len + name.len + 2 <= buf.len) {
                buf[len] = '/';
                @memcpy(buf[len + 1 ..][0..name.len], name);
                buf[len + 1 + name.len] = 0;
                const sub = countDir(buf, len + 1 + name.len);
                if (sub > 0) total += sub;
                buf[len] = 0;
            }
        }
    }
}

/// An auxiliary vector entry, through std's getauxval, which zigo provides.
export fn auxval(kind: usize) usize {
    return std.os.linux.getauxval(kind);
}

/// The monotonic clock in nanoseconds, through std, which uses the vDSO
/// when getauxval reports one.
export fn monotonic_ns() u64 {
    var ts: linux.timespec = undefined;
    if (linux.errno(linux.clock_gettime(.MONOTONIC, &ts)) != .SUCCESS) return 0;
    return @as(u64, @intCast(ts.sec)) * std.time.ns_per_s + @as(u64, @intCast(ts.nsec));
}
