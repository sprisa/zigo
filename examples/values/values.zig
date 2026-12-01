//! An example of Zig's own types: structs, enums, slices and optional values
//! become Go's, and zigo provides allocators. Nothing here is for Go.
const std = @import("std");
const Allocator = std.mem.Allocator;

/// What is happening to a snapshot.
pub const Phase = enum {
    waiting,
    /// Cloning its files.
    cloning,
    done,
};

/// A copy of a directory.
pub const Snapshot = struct {
    id: []const u8,
    /// Where it is.
    path: []const u8,
    phase: Phase,
    /// How large it is, if that is known.
    size: ?u64,
};

/// More about a failure than its error.
pub const Diagnostics = struct {
    left_behind: bool = false,
    /// What it failed on.
    path: []const u8 = "",
    calls: u32 = 0,
};

pub const Options = struct {
    prefix: ?[]const u8,
    phases: []const Phase,
    /// The first to return, then how many.
    range: struct { first: usize, count: ?usize },
};

/// Returns the snapshots in dir. If it fails, diagnostics says on what.
pub fn list(arena: Allocator, dir: []const u8, options: Options, diagnostics: ?*Diagnostics) error{ NotFound, OutOfMemory }![]const Snapshot {
    if (diagnostics) |d| d.calls += 1;
    if (std.mem.startsWith(u8, dir, "/missing")) {
        if (diagnostics) |d| d.path = try std.fmt.allocPrint(arena, "{s}/clonetree", .{dir});
        return error.NotFound;
    }
    var snapshots: std.ArrayList(Snapshot) = .empty;
    for (options.phases, 0..) |phase, i| {
        if (i < options.range.first) continue;
        if (options.range.count) |count| if (snapshots.items.len == count) break;
        const id = try std.fmt.allocPrint(arena, "{s}{d}", .{ options.prefix orelse "", i });
        try snapshots.append(arena, .{
            .id = id,
            .path = try std.fs.path.join(arena, &.{ dir, id }),
            .phase = phase,
            .size = if (phase == .done) i * 1000 else null,
        });
    }
    return snapshots.items;
}

/// Returns the phase after this one, if there is one.
pub fn next(phase: Phase) ?Phase {
    return switch (phase) {
        .waiting => .cloning,
        .cloning => .done,
        .done => null,
    };
}

/// Returns the snapshot with an ID, if there is one.
pub fn find(snapshots: []const Snapshot, id: []const u8) error{EmptyId}!?Snapshot {
    if (id.len == 0) return error.EmptyId;
    for (snapshots) |s| if (std.mem.eql(u8, s.id, id)) return s;
    return null;
}

// The rest is for tests.

/// Every kind of type, in an order that Zig changes.
pub const Everything = struct {
    a: bool,
    b: u64,
    c: i8,
    d: []const u8,
    e: ?u8,
    f: f32,
    g: ?[]const u8,
    h: [3]u16,
    i: [2]Inner,
    j: []const u32,
    k: []const []const u8,
    l: []const Inner,
    m: ?Inner,
    n: ?[]const Inner,
    o: u21,
    p: i5,
    q: Level,
    r: usize,
    s: Flags,
    t: []const ?Inner,
    u: ?*const void = null,
    v: []const [2]Level,
    w: ??u8 = null,
};

pub const Inner = struct { small: bool, name: []const u8, wide: f64, level: Level };
pub const Level = enum(i16) { low = -5, medium = 0, high = 300 };
pub const Flags = packed struct(u16) { on: bool, count: u15 };

/// The same, without what is not supported.
pub const Supported = struct {
    a: bool,
    b: u64,
    c: i8,
    d: []const u8,
    e: ?u8,
    f: f32,
    g: ?[]const u8,
    h: [3]u16,
    i: [2]Inner,
    j: []const u32,
    k: []const []const u8,
    l: []const Inner,
    m: ?Inner,
    n: ?[]const Inner,
    o: u21,
    p: i5,
    q: Level,
    r: usize,
    s: Flags,
    t: []const ?Inner,
    v: []const [2]Level,
    type: u8,
};

/// Skipped, as it has pointers.
pub fn echoEverything(value: Everything) Everything {
    return value;
}

pub fn echo(value: Supported) Supported {
    return value;
}

pub fn echoAll(values: []const Supported) error{Empty}![]const Supported {
    return if (values.len == 0) error.Empty else values;
}

pub fn echoOptional(value: ?Supported) ?Supported {
    return value;
}

pub fn echoPointer(value: *Supported, other: *const Supported) void {
    std.mem.swap([]const u8, &value.d, @constCast(&other.d));
    value.b +%= other.b;
}

/// A tree, which has itself in it.
pub const Node = struct { name: []const u8, children: []const Node };

pub fn makeTree(allocator: Allocator, depth: u8, width: u8) !Node {
    const children = try allocator.alloc(Node, if (depth == 0) 0 else width);
    for (children) |*c| c.* = try makeTree(allocator, depth - 1, width);
    return .{ .name = try std.fmt.allocPrint(allocator, "depth {d}", .{depth}), .children = children };
}

pub fn countNodes(root: Node) usize {
    var n: usize = 1;
    for (root.children) |c| n += countNodes(c);
    return n;
}

/// Two types that have each other in them.
pub const Left = struct { rights: []const Right };
pub const Right = struct { lefts: []const Left, n: u8 };

pub fn leftOf(right: Right) Left {
    return if (right.lefts.len > 0) right.lefts[0] else .{ .rights = &.{} };
}

pub fn rightOf(left: Left) ?Right {
    return if (left.rights.len > 0) left.rights[0] else null;
}

/// Returns part of Go's own memory.
pub fn trim(text: []const u8) []const u8 {
    return std.mem.trim(u8, text, " ");
}

pub fn fields(allocator: Allocator, text: []const u8) ![][]const u8 {
    var parts: std.ArrayList([]const u8) = .empty;
    var it = std.mem.tokenizeScalar(u8, text, ' ');
    while (it.next()) |part| try parts.append(allocator, part);
    return parts.items;
}

/// Returns text that ends with a 0, which Go's does not.
pub fn repeat(allocator: Allocator, text: []const u8, count: usize) ![:0]u8 {
    const result = try allocator.allocSentinel(u8, text.len * count, 0);
    for (0..count) |i| @memcpy(result[i * text.len ..][0..text.len], text);
    return result;
}

pub fn numbers(allocator: Allocator, count: usize) ![]const u64 {
    const list_ = try allocator.alloc(u64, count);
    for (list_, 0..) |*n, i| n.* = i;
    return list_;
}

pub fn optionalNumbers(which: u8) ?[]const u16 {
    return switch (which) {
        0 => null,
        1 => &.{},
        else => &.{ 1, 2 },
    };
}

/// Returns null, no text or some, or fails.
pub fn optionalText(which: u8) error{Failed}!?[]const u8 {
    return switch (which) {
        0 => null,
        1 => "",
        2 => "text",
        else => error.Failed,
    };
}

pub fn isNull(text: ?[]const u8, list_: ?[]const Inner, number: ?u32, inner: ?Inner, inner_pointer: ?*const Inner) u8 {
    return @as(u8, @intFromBool(text == null)) | @as(u8, @intFromBool(list_ == null)) << 1 |
        @as(u8, @intFromBool(number == null)) << 2 | @as(u8, @intFromBool(inner == null)) << 3 |
        @as(u8, @intFromBool(inner_pointer == null)) << 4;
}

pub fn addArrays(a: [4]u32, b: [4]u32) [4]u32 {
    return @as(@Vector(4, u32), a) + @as(@Vector(4, u32), b);
}

/// Zig and Go lay this out in the same way, so nothing is converted.
pub const Plain = extern struct { x: u32, y: u32, total: u64 };

pub fn addPlain(p: *Plain, other: *const Plain) *const Plain {
    _ = other;
    return p;
}

pub const Counter = struct { n: u32, padding: u64 };

pub fn addCounter(counter: *Counter, by: *const Counter) error{Zero}!void {
    counter.n += by.n;
    if (by.n == 0) return error.Zero;
}

/// The address of what Zig was given.
pub fn addressOf(shared: *const Same) usize {
    return @intFromPtr(shared);
}
pub const Same = extern struct { x: u32, y: u32, total: u64 };

/// Has text in it, rather than somewhere else.
pub const Inline = struct { small: bool, buf: [64]u8, len: usize, text: []const u8 };

/// Returns text that is in what it was given.
pub fn inlineText(value: *const Inline) []const u8 {
    return value.buf[0..value.len];
}

/// The same, as part of a result that could be null.
pub fn inlineTexts(value: *const Inline) error{Empty}!?[]const []const u8 {
    if (value.len == 0) return error.Empty;
    return if (value.small) null else @as(*const [1][]const u8, @ptrCast(&value.text))[0..];
}

/// Makes a struct refer to itself, and to another.
pub fn pointInside(value: *Inline, other: *const Inline) void {
    value.text = if (value.small) value.buf[0..value.len] else other.buf[0..other.len];
}

/// The same, without anything that Go copies after the call.
pub const Buffer = struct { small: bool, buf: [64]u8, len: usize };

/// Changes a struct, and returns text that is in it.
pub fn fillBuffer(buffer: *Buffer, char: u8) []const u8 {
    @memset(&buffer.buf, char);
    buffer.len = buffer.buf.len;
    return &buffer.buf;
}

/// Returns null for null, and otherwise text that is in what it was given.
pub fn optionalBufferText(buffer: ?*const Buffer) ?[]const u8 {
    return (buffer orelse return null).buf[0..];
}

/// Returns text that is in one of a slice's structs.
pub fn lastBufferText(buffers: []const Buffer) struct { small: bool, text: []const u8 } {
    const last = &buffers[buffers.len - 1];
    return .{ .small = last.small, .text = last.buf[0..last.len] };
}

/// Returns a function, which Go can only pass back to Zig.
pub fn doubler() *const fn (u32) u32 {
    return &doubled;
}

fn doubled(n: u32) u32 {
    return 2 * n;
}

pub fn apply(function: *const fn (u32) u32, n: u32) error{Zero}!u32 {
    return if (n == 0) error.Zero else function(n);
}

// These need more registers than there are, so they return their results in
// a block, rather than a register.

pub fn manyBool(a: u64, b: u64, c: u64, d: u64, e: u64, f: u64, g: u64) bool {
    return a + b + c + d + e + f == g;
}

pub fn manyLevel(a: u64, b: u64, c: u64, d: u64, e: u64, f: u64, level: Level) Level {
    return if (a + b + c + d + e + f == 0) level else .low;
}

pub fn manyFloat(a: u64, b: u64, c: u64, d: u64, e: u64, f: u64, g: f32) f32 {
    return @as(f32, @floatFromInt(a + b + c + d + e + f)) + g;
}

pub fn manyCheck(a: u64, b: u64, c: u64, d: u64, e: u64, f: u64, g: u64) error{Wrong}!void {
    if (a + b + c + d + e + f != g) return error.Wrong;
}

pub fn manyOptional(a: u64, b: u64, c: u64, d: u64, e: u64, f: u64, g: []const u8) error{Wrong}!?[]const u8 {
    if (a + b + c + d + e + f == 0) return error.Wrong;
    return if (g.len == 0) null else g;
}

/// Something that Zig keeps. Go has a pointer to it, but not its type.
pub const Handle = struct { n: u32 };

pub fn open(n: u32) !*Handle {
    const handle = try std.heap.page_allocator.create(Handle);
    handle.* = .{ .n = n };
    return handle;
}

pub fn increment(handle: *Handle) u32 {
    handle.n += 1;
    return handle.n;
}

/// Uses a handle and an allocator. It cannot keep anything in the handle.
pub fn describe(handle: *const Handle, allocator: Allocator) ![]u8 {
    return std.fmt.allocPrint(allocator, "handle {d}", .{handle.n});
}

pub fn close(handle: *Handle) void {
    std.heap.page_allocator.destroy(handle);
}

pub var chunks_freed: usize = 0;

/// Allocates blocks in many ways, and checks their contents.
pub fn stressAllocator(allocator: Allocator, seed: u64) !u64 {
    var random = std.Random.DefaultPrng.init(seed);
    const r = random.random();
    var blocks: [16][]align(1) u8 = @splat(&.{});
    var sum: u64 = 0;
    for (0..500) |i| {
        const block = &blocks[r.uintLessThan(usize, blocks.len)];
        for (block.*) |b| if (b != @as(u8, @truncate(block.len))) @panic("a block changed");
        const len = if (i % 100 == 0) r.uintLessThan(usize, 200_000) else r.uintLessThan(usize, 300);
        switch (r.uintLessThan(u8, 4)) {
            0 => {
                allocator.free(block.*);
                block.* = &.{};
            },
            1 => block.* = try allocator.realloc(block.*, len),
            2 => if (allocator.resize(block.*, len)) {
                block.len = len;
            },
            else => block.* = try allocator.alignedAlloc(u8, .@"1", len),
        }
        @memset(block.*, @truncate(block.len));
        sum += block.len;
        const aligned = try allocator.alignedAlloc(u8, .@"64", 1 + len % 7);
        if (@intFromPtr(aligned.ptr) % 64 != 0) @panic("a block is not aligned");
        @memset(aligned, 0xff);
    }
    return sum;
}

/// Grows the last block, which can stay where it is only while there is room
/// for it. Returns how many times it did.
pub fn growBlock(allocator: Allocator) !usize {
    var stayed: usize = 0;
    var block = try allocator.alloc(u8, 1);
    block[0] = 1;
    while (block.len < 1 << 20) {
        // Nothing has room for this yet, as it only gets as much as it needs.
        if (allocator.resize(block, 1 << 30)) @panic("it grew past the end of its memory");
        const old = block.len;
        const ptr = block.ptr;
        block = try allocator.realloc(block, old + old / 2 + 1);
        stayed += @intFromBool(block.ptr == ptr);
        for (block[0..old]) |b| if (b != 1) @panic("the block changed");
        @memset(block[old..], 1);
    }
    allocator.free(block);
    const again = try allocator.alloc(u8, 10);
    if (again.ptr != block.ptr) @panic("freeing the last block did not let it be used again");
    if (!allocator.resize(again, 5)) @panic("it could not shrink");
    return stayed;
}

pub fn failToAllocate(allocator: Allocator) !void {
    _ = try allocator.alloc(u8, std.math.maxInt(usize) - 100);
}

pub fn panicAfterAllocating(allocator: Allocator, size: usize) !void {
    @memset(try allocator.alloc(u8, size), 1);
    @panic("after allocating");
}

/// Parameters called what generated code uses must still work.
pub fn names(new: ?*Diagnostics, out: *Diagnostics, memory: ?u8, copier: []const Inner, i: *Diagnostics, r: Node) error{Failed}!?Inner {
    if (new) |n| n.path = "new";
    out.path = "out";
    i.path = r.name;
    if (memory == null) return error.Failed;
    return if (copier.len > 0) copier[0] else null;
}

// Go cannot call these safely, and zigo.go says why.

/// The Handle would be freed as soon as this returned.
pub fn openWith(allocator: Allocator) !*Handle {
    return allocator.create(Handle);
}

pub fn append(allocator: Allocator, text: *std.ArrayList(u8)) !void {
    try text.append(allocator, 'x');
}

/// Zig would write after the end of Go's memory.
pub fn appendTo(text: *std.ArrayList(u8)) void {
    text.appendAssumeCapacity('x');
}

pub fn keep(allocator: Allocator, anything: *anyopaque) void {
    _ = allocator;
    _ = anything;
}

/// Copying it would not be atomic.
pub fn cancel(canceled: *struct { flag: std.atomic.Value(bool) }) void {
    canceled.flag.store(true, .release);
}

pub fn change(values: []Inner) void {
    for (values) |*v| v.small = true;
}

// Results that Go has on its stack until it copies them, or that point into
// what it passes.

/// Returns the parts of text between spaces, which point into it. Some can be
/// empty.
pub fn pieces(gpa: std.mem.Allocator, text: []const u8) ![]const []const u8 {
    var found: std.ArrayList([]const u8) = .empty;
    var parts = std.mem.splitScalar(u8, text, ' ');
    while (parts.next()) |part| try found.append(gpa, part);
    return found.items;
}

/// The same, with more parameters than there are registers for.
pub fn manyPieces(a: u64, b: u64, c: u64, gpa: std.mem.Allocator, text: []const u8, d: u64) ![]const []const u8 {
    if (a + b + c != d) return error.Wrong;
    return pieces(gpa, text);
}

pub const Mixed = struct {
    text: []const u8,
    empty: []const u8,
    numbers: []const u32,
    none: []const u32,
    missing: ?[]const u32,
    maybe: ?u64,
    n: u64,
};

const primes = [_]u32{ 2, 3, 5, 7 };

/// Returns some of everything, in a fast or regular call.
pub fn mixed(text: []const u8, n: u64) Mixed {
    return .{
        .text = text,
        .empty = text[0..0],
        .numbers = primes[0..@min(n, primes.len)],
        .none = &.{},
        .missing = null,
        .maybe = n,
        .n = n,
    };
}

pub const Sums = struct { sum: u64, product: u64, text: [16]u8 };

/// Has no pointers, and is short enough for a fast call.
pub fn sums(a: u32, b: u32) Sums {
    return .{ .sum = @as(u64, a) + b, .product = @as(u64, a) * b, .text = @splat(@truncate(a)) };
}

/// The same, as a regular call, and fails if they are the same.
pub fn slowSums(a: u32, b: u32) error{Same}!Sums {
    if (a == b) return error.Same;
    var result = sums(0, b);
    for (0..a) |_| {
        result.sum += 1;
        result.product += b;
        std.mem.doNotOptimizeAway(&result);
    }
    result.text = @splat(@truncate(a));
    return result;
}

/// Has more parameters than there are registers for.
pub fn manySums(a: u32, b: u32, c: u32, d: u32, e: u32, f: u32, g: u32) Sums {
    return sums(a + b + c + d, e + f + g);
}
