//! An example of streams and bulk input, which pass many rows in each call.
const std = @import("std");
const builtin = @import("builtin");
const zigo = @import("zigo");

const gpa = std.heap.smp_allocator;

const Level = enum(u8) { info = 1, warning = 2, failure = 5 };

/// A line of a log. Zig can lay out its fields in any order.
const Entry = struct {
    level: Level,
    line: u32,
    message: []const u8,
    seconds: f64,
    source: []const u8,
    urgent: bool,
};

/// Parses lines such as "2 1.5 disk: almost full": a level, a time, a source
/// and a message.
const Parser = struct {
    text: []const u8,
    rest: []const u8,
    line: u32 = 0,

    pub fn next(p: *Parser) !?Entry {
        if (p.rest.len == 0) return null;
        const end = std.mem.indexOfScalar(u8, p.rest, '\n') orelse p.rest.len;
        const line = p.rest[0..end];
        p.rest = p.rest[@min(end + 1, p.rest.len)..];
        p.line += 1;
        var parts = std.mem.splitScalar(u8, line, ' ');
        const level = try std.fmt.parseInt(u8, parts.first(), 10);
        const seconds = try std.fmt.parseFloat(f64, parts.next() orelse return error.MissingTime);
        const source = std.mem.trimEnd(u8, parts.next() orelse return error.MissingSource, ":");
        return .{
            .level = std.enums.fromInt(Level, level) orelse return error.UnknownLevel,
            .line = p.line,
            .message = parts.rest(),
            .seconds = seconds,
            .source = source,
            .urgent = level >= @as(u8, 2),
        };
    }
};

/// Returns a parser of a copy of text, or null if there is no memory.
export fn parser_new(text: zigo.String, out: **Parser) bool {
    const copy = gpa.dupe(u8, text.slice()) catch return false;
    out.* = gpa.create(Parser) catch {
        gpa.free(copy);
        return false;
    };
    out.*.* = .{ .text = copy, .rest = copy };
    return true;
}

export fn parser_free(p: *Parser) void {
    gpa.free(p.text);
    gpa.destroy(p);
}

/// Adds up log entries.
const Totals = extern struct {
    entries: u64 = 0,
    urgent: u64 = 0,
    bytes: u64 = 0,
    seconds: f64 = 0,
    hash: u64 = 0,

    fn add(t: *Totals, e: Entry) !void {
        if (e.message.len == 0) return error.EmptyMessage;
        t.entries += 1;
        t.urgent += @intFromBool(e.urgent);
        t.bytes += e.message.len + e.source.len;
        t.seconds += e.seconds;
        t.hash = std.hash.Wyhash.hash(t.hash +% e.line, e.source);
        t.hash = std.hash.Wyhash.hash(t.hash, e.message);
    }
};

comptime {
    zigo.stream("parse", Parser, .{});
    zigo.forEach("add_entries", Totals.add, .{});
}

// The rest is for tests.

/// Counts up to last. Its rows need no conversion in Go.
const Counter = extern struct {
    last: u64,
    n: u64 = 0,
    /// How often next ran.
    calls: u64 = 0,
    /// Panics when it gets to this, if it is not 0.
    panic_at: u64 = 0,
    /// Fails when it gets to this, if it is not 0.
    fail_at: u64 = 0,
    sleep_us: u64 = 0,

    const Row = struct { odd: bool, n: u64, half: f32, small: i16 };

    pub fn next(c: *Counter) ?Row {
        c.calls += 1;
        // After the last row, it starts again, which Go must not see.
        if (c.n == c.last) {
            c.n = 0;
            return null;
        }
        c.n += 1;
        if (c.n == c.panic_at) @panic("at panic_at");
        if (c.sleep_us > 0) sleep(c.sleep_us);
        return .{
            .n = c.n,
            .odd = c.n % 2 == 1,
            .half = @as(f32, @floatFromInt(c.n)) / 2,
            .small = -@as(i16, @intCast(c.n % 1000)),
        };
    }
};

fn sleep(us: u64) void {
    const sec, const nsec = .{ us / 1_000_000, us % 1_000_000 * 1000 };
    // Go's signals interrupt it.
    if (builtin.os.tag == .linux) {
        const linux = std.os.linux;
        var t: linux.timespec = .{ .sec = @intCast(sec), .nsec = @intCast(nsec) };
        while (linux.errno(linux.nanosleep(&t, &t)) == .INTR) {}
    } else {
        var t: std.c.timespec = .{ .sec = @intCast(sec), .nsec = @intCast(nsec) };
        while (std.c.nanosleep(&t, &t) != 0 and std.c._errno().* == @backingInt(std.c.E.INTR)) {}
    }
}

/// The same, one at a time.
const Single = extern struct {
    counter: Counter,

    pub fn next(s: *Single) ?Counter.Row {
        return s.counter.next();
    }
};

/// Returns rows with text of given sizes, in a buffer it changes each time.
const Texts = extern struct {
    sizes: [*]const u32,
    len: u64,
    buf: [*]u8,
    i: u64 = 0,
    fail_at: u64 = 0,

    const Row = struct { a: []const u8, i: u64, b: [:0]const u8, c: []u8 };

    pub fn next(t: *Texts) error{ AtFailAt, OutOfMemory }!?Row {
        if (t.i == t.len) return null;
        const size = t.sizes[t.i];
        t.i += 1;
        if (t.i == t.fail_at) return error.AtFailAt;
        @memset(t.buf[0..size], 'a' + @as(u8, @intCast(t.i % 26)));
        return .{ .a = t.buf[0..size], .i = t.i, .b = "b", .c = t.buf[0 .. size / 2] };
    }
};

/// Every type a row can have, and its fields' offsets.
const Everything = struct {
    a: i8,
    b: u64,
    c: u8,
    d: i16,
    e: bool,
    f: u16,
    g: f32,
    h: isize,
    i: i32,
    j: []const u8,
    k: usize,
    l: f64,
    m: Level,
    n: u32,
    type: i64,
};

/// Returns the rows it was given last.
const Echo = extern struct {
    row: [@sizeOf(Everything)]u8 align(8) = undefined,
    full: bool = false,
    each: u64 = 0,
    nulls: u64 = 0,

    pub fn next(e: *Echo) ?Everything {
        if (!e.full) return null;
        e.full = false;
        return @as(*Everything, @ptrCast(&e.row)).*;
    }

    fn put(e: *Echo, row: Everything) void {
        e.each += 1;
        e.nulls += @intFromBool(row.j.len == 0);
        @as(*Everything, @ptrCast(&e.row)).* = row;
        // Go's text must not be kept.
        @as(*Everything, @ptrCast(&e.row)).j = "kept";
        e.full = true;
    }
};

export fn echo_size() usize {
    return @sizeOf(Echo);
}

/// Adds up numbers, one call for each, and records how many it had before
/// each batch.
const Sum = extern struct {
    total: i64 = 0,
    rows: u64 = 0,
    fail_at: u64 = 0,
    panic_at: u64 = 0,

    const Row = struct { n: i64 };

    fn add(s: *Sum, row: Row) error{AtFailAt}!void {
        if (s.rows + 1 == s.fail_at) return error.AtFailAt;
        if (s.rows + 1 == s.panic_at) @panic("at panic_at");
        s.rows += 1;
        s.total += row.n;
    }
};

comptime {
    zigo.stream("count", Counter, .{});
    zigo.stream("count_singly", Single, .{ .max_rows = 1 });
    zigo.stream("texts", Texts, .{});
    zigo.stream("echo", Echo, .{ .max_rows = 1000 });
    zigo.forEach("put", Echo.put, .{ .max_rows = 3 });
    zigo.forEach("add_numbers", Sum.add, .{});
    zigo.forEach("add_singly", Sum.add, .{ .max_rows = 1 });
}
