//! Uses libc from Zig. On Linux, zigo notices that the library needs libc,
//! and links Zig's copy of musl, adapted to run inside a Go process: see
//! libc.go at the root of the repository. On macOS, it is libSystem. These
//! functions check that they work there.
const std = @import("std");
const on_linux = @import("builtin").os.tag == .linux;
const zigo = @import("zigo");
const c = std.c;

extern fn snprintf(buf: [*]u8, len: usize, format: [*:0]const u8, ...) c_int;
extern fn getenv(name: [*:0]const u8) ?[*:0]const u8;
extern fn usleep(usec: c_uint) c_int;
extern fn strtod(s: [*:0]const u8, end: ?*[*:0]const u8) f64;
extern fn qsort(base: *anyopaque, count: usize, size: usize, compare: *const fn (*const anyopaque, *const anyopaque) callconv(.c) c_int) void;
extern fn abort() noreturn;
extern fn exit(code: c_int) noreturn;
extern fn raise(signal: c_int) c_int;
// What C's assert calls, on Linux and on macOS.
extern fn __assert_fail(expr: [*:0]const u8, file: [*:0]const u8, line: c_int, func: [*:0]const u8) noreturn;
extern fn __assert_rtn(func: [*:0]const u8, file: [*:0]const u8, line: c_int, expr: [*:0]const u8) noreturn;

extern fn malloc(size: usize) ?[*]u8;
extern fn calloc(count: usize, size: usize) ?[*]u8;
extern fn realloc(ptr: ?*anyopaque, size: usize) ?[*]u8;
extern fn free(ptr: ?*anyopaque) void;
const usableSize = @extern(*const fn (ptr: ?*anyopaque) callconv(.c) usize, .{
    .name = if (on_linux) "malloc_usable_size" else "malloc_size",
});
extern fn posix_memalign(result: *?*anyopaque, alignment: usize, size: usize) c_int;

const FILE = opaque {};
extern fn fopen(path: [*:0]const u8, mode: [*:0]const u8) ?*FILE;
extern fn fprintf(f: *FILE, format: [*:0]const u8, ...) c_int;
extern fn fclose(f: *FILE) c_int;

extern fn pthread_create(thread: *usize, attr: ?*const anyopaque, start: *const fn (?*anyopaque) callconv(.c) ?*anyopaque, arg: ?*anyopaque) c_int;
const Key = c.pthread_key_t;
extern fn pthread_key_create(key: *Key, destructor: ?*const anyopaque) c_int;
extern fn pthread_key_delete(key: Key) c_int;
extern fn pthread_setspecific(key: Key, value: ?*const anyopaque) c_int;
extern fn pthread_getspecific(key: Key) ?*anyopaque;

// Set by a constructor, which must run before the first call.
var constructed: bool = false;

fn construct() callconv(.c) void {
    constructed = true;
}

export const constructor: *const fn () callconv(.c) void linksection(if (on_linux) ".init_array" else "__DATA,__mod_init_func,mod_init_funcs") = &construct;

export fn constructor_ran() bool {
    return constructed;
}

/// Formats through libc's printf, with its floating-point code.
export fn format(buf: zigo.Bytes, number: *const f64) c_int {
    return snprintf(buf.ptr, buf.len, "%.3f|%s|%d|%lld", number.*, "ok", @as(c_int, 42), @as(c_longlong, 1) << 40);
}

/// Copies an environment variable's value into buf, returning its length or
/// -1. name must end with a zero byte.
export fn env(name: [*:0]const u8, buf: zigo.Bytes) c_int {
    const value = getenv(name) orelse return -1;
    return snprintf(buf.ptr, buf.len, "%s", value);
}

export fn parse(s: [*:0]const u8, result: *f64) void {
    result.* = strtod(s, null);
}

/// Returns errno after opening a file that does not exist.
export fn open_errno() c_int {
    c._errno().* = 0;
    _ = c.open("/does/not/exist", .{});
    return c._errno().*;
}

/// Sets errno to value, then checks it count times while sleeping. Returns
/// any other value it finds, or 0. A signal that interrupts the sleep sets
/// errno to EINTR. On macOS, usleep sets it even when it succeeds, so this
/// lets another thread run instead.
export fn keep_errno(value: c_int, count: u32) c_int {
    c._errno().* = value;
    for (0..count) |_| {
        const interrupted = on_linux and usleep(10) != 0;
        if (!on_linux) _ = c.sched_yield();
        const got = c._errno().*;
        if (interrupted and got == @backingInt(c.E.INTR)) {
            c._errno().* = value;
        } else if (got != value) {
            return got;
        }
    }
    return 0;
}

var mutex: c.pthread_mutex_t = .{};
var counter: u64 = 0;

/// Adds count to a counter, one at a time, under a pthread mutex. Returns
/// the counter.
export fn count_locked(count: u32) u64 {
    for (0..count) |i| {
        _ = c.pthread_mutex_lock(&mutex);
        defer _ = c.pthread_mutex_unlock(&mutex);
        const n = counter;
        if (i % 64 == 0) _ = usleep(1);
        counter = n + 1;
    }
    _ = c.pthread_mutex_lock(&mutex);
    defer _ = c.pthread_mutex_unlock(&mutex);
    return counter;
}

var file: ?*FILE = null;

/// Opens the shared stream write_lines writes to.
export fn open_file(path: [*:0]const u8) bool {
    file = fopen(path, "w");
    return file != null;
}

/// Writes count lines to the shared stream, each in one fprintf call, which
/// libc must not mix with other calls' output.
export fn write_lines(writer: u32, count: u32) void {
    for (0..count) |i| {
        _ = fprintf(file.?, "<%u:%u:abcdefghijklmnopqrstuvwxyz>\n", writer, @as(c_uint, @intCast(i)));
    }
}

export fn close_file() bool {
    defer file = null;
    return fclose(file.?) == 0;
}

fn threadMain(arg: ?*anyopaque) callconv(.c) ?*anyopaque {
    return arg;
}

/// Returns pthread_create's result.
export fn start_thread() c_int {
    var thread: usize = 0;
    return pthread_create(&thread, null, threadMain, null);
}

/// Checks that thread-specific data works within a call.
export fn thread_specific() bool {
    var key: Key = 0;
    if (pthread_key_create(&key, null) != 0) return false;
    defer _ = pthread_key_delete(key);
    var value: u8 = 0;
    if (pthread_getspecific(key) != null) return false;
    _ = pthread_setspecific(key, &value);
    return pthread_getspecific(key) == @as(?*anyopaque, &value);
}

/// Reports whether libc's thread ID is the kernel's. Only Linux has it.
export fn thread_id_matches() bool {
    if (!on_linux) return true;
    return @extern(*const fn () callconv(.c) c_int, .{ .name = "gettid" })() == std.os.linux.gettid();
}

/// What pthread_create returns when there are no threads.
export fn enosys() c_int {
    return @backingInt(c.E.NOSYS);
}

export fn call_abort() void {
    abort();
}

export fn call_exit() void {
    exit(3);
}

export fn call_raise() void {
    _ = raise(6);
}

export fn call_assert() void {
    if (on_linux) __assert_fail("1 == 2", "example.c", 7, "check");
    __assert_rtn("check", "example.c", 7, "1 == 2");
}

fn compareAborts(_: *const anyopaque, _: *const anyopaque) callconv(.c) c_int {
    abort();
}

/// Aborts from a callback, with libc's frames on the stack.
export fn abort_in_qsort() void {
    var values = [_]u32{ 3, 1, 2, 5, 4 };
    qsort(&values, values.len, @sizeOf(u32), compareAborts);
}

// Allocator checks. Each block is filled with a byte derived from its
// address and size, to catch blocks that overlap.

fn pattern(p: [*]const u8, len: usize) u8 {
    return @truncate((@intFromPtr(p) >> 4) ^ len);
}

fn check(p: [*]const u8, len: usize) bool {
    const want = pattern(p, len);
    var i: usize = 0;
    while (i < len) : (i += 1 + len / 64) if (p[i] != want) return false;
    return p[len - 1] == want;
}

const Block = struct { ptr: ?[*]u8 = null, len: usize = 0 };

// Blocks any call can free, whichever allocated them.
var shared: [256]std.atomic.Value(usize) = @splat(.init(0));

/// Makes count random changes to a set of blocks, checking their contents.
/// Some blocks are handed to other calls to free. Returns 0, or the number
/// of the check that failed.
export fn stress_malloc(seed: u64, count: u32, max_size: usize) c_int {
    var prng: std.Random.DefaultPrng = .init(seed);
    const random = prng.random();
    var blocks: [64]Block = @splat(.{});
    defer for (blocks) |b| free(b.ptr);
    for (0..count) |_| {
        const b = &blocks[random.uintLessThan(usize, blocks.len)];
        if (b.ptr) |p| if (!check(p, b.len)) return 1;
        // Mostly small sizes, with some up to max_size.
        const limit = @as(usize, 1) << random.intRangeAtMost(u6, 4, std.math.log2_int(usize, max_size));
        const len = random.intRangeAtMost(usize, 1, limit);
        switch (random.uintLessThan(u8, 8)) {
            0 => {
                // Zeroed, even when it reuses a freed block.
                free(b.ptr);
                b.* = .{ .ptr = calloc(1, len), .len = len };
                const p = b.ptr orelse return 2;
                if (!std.mem.allEqual(u8, p[0..len], 0)) return 3;
            },
            1, 2 => {
                // Keeps the contents that fit.
                const old_len = b.len;
                const old = if (b.ptr) |p| pattern(p, old_len) else 0;
                const p = realloc(b.ptr, len) orelse return 4;
                if (b.ptr != null and !std.mem.allEqual(u8, p[0..@min(len, old_len)], old)) return 5;
                b.* = .{ .ptr = p, .len = len };
            },
            3 => {
                const alignment = @as(usize, 1) << random.intRangeAtMost(u6, 3, 17);
                var p: ?*anyopaque = null;
                if (posix_memalign(&p, alignment, len) != 0) return 6;
                if (@intFromPtr(p) % alignment != 0) return 7;
                free(b.ptr);
                b.* = .{ .ptr = @ptrCast(p), .len = len };
            },
            4 => {
                // Swap with a block another call may have allocated.
                const p = malloc(@max(len, 16)) orelse return 8;
                @as(*align(1) usize, @ptrCast(p)).* = ~@intFromPtr(p);
                const other = shared[random.uintLessThan(usize, shared.len)].swap(@intFromPtr(p), .acq_rel);
                if (other != 0) {
                    const q: *usize = @ptrFromInt(other);
                    if (q.* != ~other) return 9;
                    free(q);
                }
                continue;
            },
            else => {
                free(b.ptr);
                b.* = .{ .ptr = malloc(len), .len = len };
                if (b.ptr == null) return 10;
            },
        }
        const p = b.ptr.?;
        if (@intFromPtr(p) % 8 != 0) return 11;
        if (usableSize(p) < b.len) return 12;
        @memset(p[0..b.len], pattern(p, b.len));
    }
    return 0;
}

/// Allocates and frees a block of size bytes count times, touching each
/// page.
export fn churn(size: usize, count: u32) bool {
    for (0..count) |_| {
        const p = malloc(size) orelse return false;
        defer free(p);
        var i: usize = 0;
        while (i < size) : (i += 4096) @as(*volatile u8, &p[i]).* = 1;
    }
    return true;
}

/// Checks that impossible sizes fail with ENOMEM instead of overflowing.
export fn malloc_limits() bool {
    const huge = std.math.maxInt(usize);
    // The compiler knows malloc, and removes calls whose results go unused.
    // Calling through a volatile pointer stops it.
    var malloc_ptr: *const fn (usize) callconv(.c) ?[*]u8 = &malloc;
    var calloc_ptr: *const fn (usize, usize) callconv(.c) ?[*]u8 = &calloc;
    const m = @as(*volatile @TypeOf(malloc_ptr), &malloc_ptr).*;
    const z = @as(*volatile @TypeOf(calloc_ptr), &calloc_ptr).*;
    for ([_]usize{ huge, huge - 8, huge / 2, huge / 2 + 1 }) |size| {
        c._errno().* = 0;
        if (m(size) != null or c._errno().* != @backingInt(c.E.NOMEM)) return false;
    }
    if (z(huge / 2, 3) != null or z(1 << 33, 1 << 33) != null) return false;
    const p = m(0) orelse return false;
    defer free(p);
    const q = m(0) orelse return false;
    defer free(q);
    return p != q;
}

// Checks of zig/memory.zig's functions, or on macOS, libSystem's, against
// simple versions. Buffers end
// where an unreadable page starts, or start where one ends, so reading into
// another page crashes. The compiler knows these functions, so they are
// called through volatile pointers, which stops it from replacing the calls.

const memory = struct {
    extern fn memcmp(a: [*]const u8, b: [*]const u8, n: usize) c_int;
    extern fn bcmp(a: [*]const u8, b: [*]const u8, n: usize) c_int;
    extern fn memchr(s: [*]const u8, value: c_int, n: usize) ?[*]const u8;
    extern fn strlen(s: [*]const u8) usize;
    extern fn strcspn(s: [*]const u8, reject: [*:0]const u8) usize;
    extern fn strspn(s: [*]const u8, accept: [*:0]const u8) usize;
};

fn hidden(comptime f: anytype) *const @TypeOf(f) {
    var p: *const @TypeOf(f) = &f;
    return @as(*volatile *const @TypeOf(f), &p).*;
}

/// Maps a readable and writable area between two unreadable ones.
fn guardedArea() ?[]u8 {
    const unit = 64 << 10; // A multiple of the page size.
    const all = c.mmap(null, 3 * unit, .{}, .{ .TYPE = .PRIVATE, .ANONYMOUS = true }, -1, 0);
    if (all == c.MAP_FAILED) return null;
    const p: [*]align(std.heap.page_size_min) u8 = @ptrFromInt(@intFromPtr(all) + unit);
    if (c.mprotect(p, unit, .{ .READ = true, .WRITE = true }) != 0) return null;
    return p[0..unit];
}

fn sign(x: c_int) i2 {
    return if (x < 0) -1 else if (x > 0) 1 else 0;
}

fn simpleCompare(a: []const u8, b: []const u8) i2 {
    for (a, b) |x, y| if (x != y) return if (x < y) -1 else 1;
    return 0;
}

/// Checks memcmp and bcmp with every length up to 80, all alignments, and a
/// difference at each position, or two. Returns 0, or the failed check.
export fn check_memcmp() c_int {
    const memcmp = hidden(memory.memcmp);
    const bcmp = hidden(memory.bcmp);
    const left = guardedArea() orelse return 1;
    const right = guardedArea() orelse return 1;
    var prng: std.Random.DefaultPrng = .init(1);
    const random = prng.random();
    // Pairs that order differently as signed bytes or little-endian words.
    const pairs = [_][2]u8{ .{ 0, 1 }, .{ 0x7f, 0x80 }, .{ 0, 0xff }, .{ 0x80, 0xff } };
    for (0..81) |n| {
        for (0..17) |gap| {
            // At gap 0, both end at an unreadable page. Otherwise, one
            // starts at one, and the other has every alignment.
            const a = if (gap == 0) left[left.len - n ..] else left[0..n];
            const b = if (gap == 0) right[right.len - n ..] else right[right.len - n - gap ..][0..n];
            random.bytes(a);
            @memcpy(b, a);
            if (memcmp(a.ptr, b.ptr, n) != 0 or bcmp(a.ptr, b.ptr, n) != 0) return 2;
            for (0..n) |i| {
                for (pairs) |pair| {
                    a[i] = pair[0];
                    b[i] = pair[1];
                    if (sign(memcmp(a.ptr, b.ptr, n)) != -1 or sign(memcmp(b.ptr, a.ptr, n)) != 1) return 3;
                    if (bcmp(a.ptr, b.ptr, n) == 0) return 4;
                    // Only the first difference counts.
                    const j = random.uintLessThan(usize, n);
                    const saved = b[j];
                    b[j] = random.int(u8);
                    if (sign(memcmp(a.ptr, b.ptr, n)) != simpleCompare(a, b)) return 5;
                    b[j] = saved;
                }
                b[i] = a[i];
            }
        }
    }
    return 0;
}

/// Checks the other functions with every length up to 80, at the start and
/// the end of the area, with all alignments. Returns 0, or the failed check.
export fn check_strings() c_int {
    const strlen = hidden(memory.strlen);
    const memchr = hidden(memory.memchr);
    const strcspn = hidden(memory.strcspn);
    const strspn = hidden(memory.strspn);
    const area = guardedArea() orelse return 1;
    var prng: std.Random.DefaultPrng = .init(2);
    const random = prng.random();
    const sets = [_][:0]const u8{ "", "a", "ab", "aa", "abc", "\x80", "\x7f\xff", "xyz\x01\xfe\x80" };
    for (0..81) |n| {
        for (0..34) |place| {
            // What comes before and after must not matter: here, it is every
            // byte the functions look for.
            for (area[0..256], 0..) |*byte, i| byte.* = "ab\x00\x80\xff"[i % 5];
            for (area[area.len - 256 ..], 0..) |*byte, i| byte.* = "ab\x00\x80\xff"[i % 5];
            const s = if (place < 17) area[place..][0 .. n + 1] else area[area.len - n - 1 - (place - 17) ..][0 .. n + 1];
            for (0..6) |round| {
                for (s[0..n]) |*byte| {
                    // Mostly one byte, so that matches come late, or never.
                    byte.* = if (random.uintLessThan(usize, 24) < round) "abcxyz\x01\x7f\x80\xfe\xff"[random.uintLessThan(usize, 11)] else 'm';
                }
                s[n] = 0;
                if (strlen(s.ptr) != n) return 2;
                for (sets) |set| {
                    var in: usize = 0;
                    while (std.mem.indexOfScalar(u8, set, s[in]) != null) in += 1;
                    if (strspn(s.ptr, set) != in) return 3;
                    var out: usize = 0;
                    while (out < n and std.mem.indexOfScalar(u8, set, s[out]) == null) out += 1;
                    if (strcspn(s.ptr, set) != out) return 4;
                }
                if (strspn(s.ptr, "mabcxyz\x01\x7f\x80\xfe\xff") != n) return 5;
                for ([_]c_int{ 'a', 'm', 0, 0x80, 0xff, -1, 'a' + 256 }) |value| {
                    const byte: u8 = @truncate(@as(c_uint, @bitCast(value)));
                    // Without its last byte, and all of it.
                    for ([_]usize{ n, n + 1 }) |len| {
                        const want: ?[*]const u8 = if (std.mem.indexOfScalar(u8, s[0..len], byte)) |i| s.ptr + i else null;
                        if (memchr(s.ptr, value, len) != want) return 6;
                    }
                }
            }
        }
    }
    return 0;
}

/// Searches a string of size bytes for each of its size / 8 matches, as
/// SQLite's LIKE does. This must take time in proportion to size.
export fn search_matches(size: usize) usize {
    const s = (malloc(size + 1) orelse return 0)[0 .. size + 1];
    defer free(s.ptr);
    for (s, 0..) |*byte, i| byte.* = if (i % 8 == 7) 'x' else 'a';
    s[size] = 0;
    const strcspn = hidden(memory.strcspn);
    var found: usize = 0;
    var i: usize = 0;
    while (true) {
        i += strcspn(s.ptr + i, "xX");
        if (s[i] == 0) return found;
        found += 1;
        i += 1;
    }
}
