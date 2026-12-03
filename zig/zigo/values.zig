//! Converts between Zig's values and Go's, for functions.zig.
//!
//! Zig can lay out its own types in any way, so these are read and written as
//! the Go types that zigo generates for them:
//!
//! - []const u8 is a string, and other slices are Go's, which also have a
//!   capacity. A null one is nil, except for ?[]const u8, as strings cannot
//!   be nil.
//! - Other optional values are pointers, which are nil if they are null.
//! - Enums and integers are Go's next larger integers.
//! - Structs have the same fields, in the order they are declared in.
//!
//! What Zig reads can point to Go's memory, which must not change or be
//! kept. What it writes can point to memory that Zig or Memory owns, so Go
//! copies it before anything can change that. Zig must only write pointers
//! where Go had none, or where Go still has what was there in another place:
//! the garbage collector does not see these writes.
const std = @import("std");
const Allocator = std.mem.Allocator;

/// What functions' allocators and conversions use for one call. Go starts it
/// with some of its own memory, so that most calls do not need more, and
/// frees the rest, including after a panic. It must match memoryBlock in
/// values.go, in zigo's runtime.
pub const Memory = extern struct {
    /// What is left of the current chunk. All addresses in it are free.
    next: usize,
    end: usize,
    /// The chunks that Go must free.
    chunks: ?*Chunk,

    pub const Chunk = extern struct { previous: ?*Chunk, size: usize };
    pub const min_chunk = 64 << 10;

    pub fn allocator(m: *Memory) Allocator {
        return .{ .ptr = m, .vtable = &.{ .alloc = alloc, .resize = resize, .remap = remap, .free = free } };
    }

    fn alloc(context: *anyopaque, len: usize, alignment: std.mem.Alignment, _: usize) ?[*]u8 {
        const m: *Memory = @ptrCast(@alignCast(context));
        return m.take(len, alignment) orelse {
            // Enough for any alignment.
            const needed = std.math.add(usize, len, @sizeOf(Chunk) + alignment.toByteUnits()) catch return null;
            const previous = if (m.chunks) |c| c.size else 0;
            const size = @max(needed, min_chunk, previous *| 2);
            const pages = std.heap.page_allocator.alignedAlloc(u8, .of(Chunk), size) catch return null;
            const chunk: *Chunk = @ptrCast(pages.ptr);
            chunk.* = .{ .previous = m.chunks, .size = size };
            m.chunks = chunk;
            m.next = @intFromPtr(chunk) + @sizeOf(Chunk);
            m.end = @intFromPtr(chunk) + size;
            return m.take(len, alignment);
        };
    }

    pub fn take(m: *Memory, len: usize, alignment: std.mem.Alignment) ?[*]u8 {
        const start = std.math.add(usize, m.next, alignment.toByteUnits() - 1) catch return null;
        const aligned = alignment.backward(start);
        if (aligned > m.end or len > m.end - aligned) return null;
        m.next = aligned + len;
        return @ptrFromInt(aligned);
    }

    /// Only the last allocation can change size, or be used again.
    pub fn resize(context: *anyopaque, memory: []u8, _: std.mem.Alignment, new_len: usize, _: usize) bool {
        const m: *Memory = @ptrCast(@alignCast(context));
        const start = @intFromPtr(memory.ptr);
        if (start + memory.len != m.next) return new_len <= memory.len;
        if (new_len > m.end - start) return false;
        m.next = start + new_len;
        return true;
    }

    pub fn remap(context: *anyopaque, memory: []u8, alignment: std.mem.Alignment, new_len: usize, ra: usize) ?[*]u8 {
        return if (resize(context, memory, alignment, new_len, ra)) memory.ptr else null;
    }

    pub fn free(context: *anyopaque, memory: []u8, _: std.mem.Alignment, _: usize) void {
        const m: *Memory = @ptrCast(@alignCast(context));
        if (@intFromPtr(memory.ptr) + memory.len == m.next) m.next = @intFromPtr(memory.ptr);
    }

    /// Frees the chunks. Go calls this after copying the result.
    pub fn freeChunks(m: *Memory) callconv(.c) void {
        while (m.chunks) |chunk| {
            m.chunks = chunk.previous;
            const pages: [*]align(@alignOf(Chunk)) u8 = @ptrCast(chunk);
            std.heap.page_allocator.free(pages[0..chunk.size]);
        }
    }

    pub fn create(m: *Memory, comptime T: type, n: usize) []T {
        return m.allocator().alloc(T, n) catch @panic("out of memory");
    }

    fn createBytes(m: *Memory, count: usize, item: usize) [*]u8 {
        const len = std.math.mul(usize, count, item) catch @panic("out of memory");
        return (m.allocator().alignedAlloc(u8, .@"8", len) catch @panic("out of memory")).ptr;
    }
};

/// Large types take a lot of work to lay out.
const branch_quota = 10_000_000;

/// Whether Zig reads a value from Go, or writes one for it.
pub const Direction = enum { read, write };

/// Returns why a T cannot be converted, or null.
pub fn problem(comptime T: type, comptime direction: Direction) ?[]const u8 {
    return problemIn(T, direction, &.{});
}

fn problemIn(comptime T: type, comptime direction: Direction, comptime outer: []const type) ?[]const u8 {
    @setEvalBranchQuota(branch_quota);
    for (outer) |O| if (O == T) return null;
    const unsupported = @typeName(T) ++ " is not supported";
    // Pointers that a function takes or returns are handled before this.
    const in_value = " in a struct, slice or result; take it as a parameter of its own, or use a slice or an index";
    if (T == std.Io) return "std.Io is only supported as a parameter of its own; take it as one, rather than as part of another type or a result";
    if (T == std.mem.Allocator) return "std.mem.Allocator is only supported as a parameter of its own; take it as one, rather than as part of another type or a result";
    return switch (@typeInfo(T)) {
        .bool => null,
        .int => |i| if (i.bits > 64) unsupported ++ "; use an integer of up to 64 bits" else null,
        .float => |f| if (f.bits != 32 and f.bits != 64) unsupported ++ "; use f32 or f64" else null,
        .@"enum" => |e| if (problemIn(e.tag_type, direction, outer) != null) unsupported ++ "; use an enum with up to 64 bits" else null,
        // Go adds padding after a struct whose last field has no size.
        .array => |a| if (a.sentinel_ptr != null)
            unsupported ++ "; use an array without a sentinel"
        else if (a.len == 0)
            unsupported ++ "; leave it out, or use an array of at least one element"
        else
            problemIn(a.child, direction, outer),
        .optional => |o| switch (@typeInfo(o.child)) {
            .optional => unsupported ++ "; use one ?",
            .pointer => if (isSlice(o.child)) problemIn(o.child, direction, outer) else unsupported ++ in_value,
            else => problemIn(o.child, direction, outer),
        },
        .pointer => |p| blk: {
            if (p.size != .slice) break :blk unsupported ++ in_value;
            if (p.attrs.@"volatile" or p.attrs.@"allowzero") break :blk unsupported ++ "; use a slice without volatile or allowzero";
            if (p.attrs.@"addrspace") |space| if (space != .generic) break :blk unsupported ++ "; use a slice in the generic address space";
            if (problemIn(p.child, direction, outer)) |reason| break :blk reason;
            if (direction == .read) {
                if (p.sentinel()) |end| {
                    if (p.child == u8 and end == 0) break :blk unsupported ++
                        ", because Go's strings and slices do not end with a 0. Take a []const u8, and make a copy that ends with one in Zig, such as with std.posix.toPosixPath or allocator.dupeSentinel";
                    break :blk unsupported ++
                        ", because Go's slices do not end with a sentinel. Take a slice without one, and make a copy that ends with one in Zig, such as with allocator.dupeSentinel";
                }
                if (p.attrs.@"align") |n| {
                    if (n > @alignOf(p.child)) break :blk unsupported ++
                        ", because Go's slices do not have its alignment. Take a slice without align, and copy it to aligned memory in Zig if it must be";
                }
                // Such as std.ArrayList, which also has how much memory there is
                // after its slice. Go's copy of the slice does not have that,
                // so Zig would write past its end.
                if (!p.attrs.@"const" and outer.len > 0)
                    break :blk unsupported ++ " in a struct, because Zig code can expect there to be memory after it; make it const";
                if (!p.attrs.@"const" and !isSame(p.child, .read))
                    break :blk unsupported ++ ", because Go would not see changes to it; make it const";
            }
            break :blk null;
        },
        .@"struct" => |s| blk: {
            if (s.layout == .@"packed") break :blk switch (@bitSizeOf(T)) {
                8, 16, 32, 64 => null,
                else => unsupported ++ "; use a packed struct of 8, 16, 32 or 64 bits",
            };
            // Copying one would not be atomic, or let others see changes.
            if (std.mem.startsWith(u8, @typeName(T), "atomic.Value(")) break :blk unsupported ++
                ", because a copy of it would not be atomic; keep it in Zig's memory, such as in a global";
            if (s.is_tuple or s.field_names.len == 0) break :blk unsupported ++ "; use a struct with named fields";
            for (s.field_names, s.field_types, s.field_attrs) |name, F, attrs| {
                if (attrs.@"comptime") break :blk @typeName(T) ++ "'s field " ++ name ++ " is comptime, which is not supported; make it a constant declared in the struct";
                if (problemIn(F, direction, outer ++ .{T})) |reason| break :blk @typeName(T) ++ "'s field " ++ name ++ ": " ++ reason;
            }
            break :blk null;
        },
        // Their names list every error.
        .error_set => "an error is only supported as what a function fails with; return it as one, as in !void",
        .error_union => "an error union is only supported as a result; take the value without the error",
        .vector => unsupported ++ "; use an array",
        .void => unsupported ++ "; leave it out",
        .noreturn => unsupported ++ "; return void, as a panic becomes a Go panic anyway",
        else => unsupported ++ "; use one of the types that the README lists",
    };
}

pub fn isSlice(comptime T: type) bool {
    return switch (@typeInfo(T)) {
        .pointer => |p| p.size == .slice,
        else => false,
    };
}

pub fn isText(comptime T: type) bool {
    return switch (@typeInfo(T)) {
        .pointer => |p| p.size == .slice and p.child == u8 and p.attrs.@"const",
        else => false,
    };
}

/// Go's integer for a Zig one. Others of the same size can have another Go
/// type: usize does.
pub fn Int(comptime T: type) type {
    const i = @typeInfo(T).int;
    return switch (i.bits) {
        8, 16, 32, 64 => T,
        else => @Int(i.signedness, switch (i.bits) {
            0...8 => 8,
            9...16 => 16,
            17...32 => 32,
            else => 64,
        }),
    };
}

/// How many bytes a T takes in Go.
pub fn sizeOf(comptime T: type) comptime_int {
    @setEvalBranchQuota(branch_quota);
    if (isText(T)) return 16;
    if (isSlice(T)) return 24;
    return switch (@typeInfo(T)) {
        .int => @sizeOf(Int(T)),
        .@"enum" => |e| sizeOf(e.tag_type),
        .array => |a| a.len * sizeOf(a.child),
        .optional => |o| if (isSlice(o.child) and !isText(o.child)) 24 else 8,
        .@"struct" => |s| if (s.layout == .@"packed") @sizeOf(T) else offsetOf(T, s.field_names.len),
        else => @sizeOf(T),
    };
}

fn alignOf(comptime T: type) comptime_int {
    @setEvalBranchQuota(branch_quota);
    return switch (@typeInfo(T)) {
        .array => |a| alignOf(a.child),
        .pointer, .optional => 8,
        .@"struct" => |s| blk: {
            if (s.layout == .@"packed") break :blk @sizeOf(T);
            var most: comptime_int = 1;
            for (s.field_types) |F| most = @max(most, alignOf(F));
            break :blk most;
        },
        else => sizeOf(T),
    };
}

/// Where a struct's field is in Go, or after the last one, its size.
pub fn offsetOf(comptime T: type, comptime field: usize) comptime_int {
    @setEvalBranchQuota(branch_quota);
    var offset: usize = 0;
    for (@typeInfo(T).@"struct".field_types, 0..) |F, i| {
        offset = std.mem.alignForward(usize, offset, alignOf(F));
        if (i == field) return offset;
        offset += sizeOf(F);
    }
    return std.mem.alignForward(usize, offset, alignOf(T));
}

/// Whether a T in Go is also one in Zig, without converting it.
pub fn isSame(comptime T: type, comptime direction: Direction) bool {
    @setEvalBranchQuota(branch_quota);
    if (@sizeOf(T) != sizeOf(T) or @alignOf(T) > alignOf(T)) return false;
    return switch (@typeInfo(T)) {
        .bool, .float => true,
        .int => Int(T) == T,
        // Go's values need to be checked.
        .@"enum" => |e| direction == .write and Int(e.tag_type) == e.tag_type,
        .array => |a| isSame(a.child, direction),
        .@"struct" => |s| blk: {
            if (s.layout == .@"packed") break :blk true;
            for (s.field_names, s.field_types, 0..) |name, F, i| {
                if (@offsetOf(T, name) != offsetOf(T, i) or !isSame(F, direction)) break :blk false;
            }
            break :blk true;
        },
        else => false,
    };
}

/// Whether a T has pointers in Go.
pub fn hasPointers(comptime T: type) bool {
    return switch (@typeInfo(T)) {
        .pointer, .optional => true,
        .array => |a| a.len > 0 and hasPointers(a.child),
        .@"struct" => |s| blk: {
            if (s.layout == .@"packed") break :blk false;
            for (s.field_types) |F| if (hasPointers(F)) break :blk true;
            break :blk false;
        },
        else => false,
    };
}

/// Whether converting a T can need memory.
pub fn needsMemory(comptime T: type, comptime direction: Direction) bool {
    return needsMemoryIn(T, direction, &.{});
}

fn needsMemoryIn(comptime T: type, comptime direction: Direction, comptime outer: []const type) bool {
    @setEvalBranchQuota(branch_quota);
    for (outer) |O| if (O == T) return false;
    return switch (@typeInfo(T)) {
        .pointer => |p| !isSame(p.child, direction),
        .optional => |o| if (isSlice(o.child) and !isText(o.child) or direction == .read)
            needsMemoryIn(o.child, direction, outer)
        else
            true,
        .array => |a| needsMemoryIn(a.child, direction, outer),
        .@"struct" => |s| blk: {
            if (s.layout == .@"packed") break :blk false;
            for (s.field_types) |F| if (needsMemoryIn(F, direction, outer ++ .{T})) break :blk true;
            break :blk false;
        },
        else => false,
    };
}

pub inline fn intFromGo(comptime T: type, v: Int(T)) T {
    return std.math.cast(T, v) orelse @panic("the value does not fit in " ++ @typeName(T));
}

pub inline fn enumFromGo(comptime T: type, v: Int(@typeInfo(T).@"enum".tag_type)) T {
    return std.enums.fromInt(T, v) orelse @panic("the value is not in " ++ @typeName(T));
}

/// Go's slice. Its string is the same, but without cap.
const Slice = extern struct { ptr: usize, len: usize, cap: usize };

/// An address for empty slices that are not null, as Go's nil ones have none.
const empty: u64 = 0;

/// Reads a T from Go. memory is null if needsMemory is false.
pub fn read(comptime T: type, from: [*]const u8, memory: ?*Memory) T {
    if (comptime isSame(T, .read)) return @as(*align(alignOf(T)) const T, @ptrCast(@alignCast(from))).*;
    switch (@typeInfo(T)) {
        .int => return intFromGo(T, read(Int(T), from, memory)),
        .@"enum" => |e| return enumFromGo(T, read(Int(e.tag_type), from, memory)),
        .array => |a| {
            var value: T = undefined;
            for (&value, 0..) |*item, i| item.* = read(a.child, from + i * sizeOf(a.child), memory);
            return value;
        },
        .optional => |o| {
            const pointer: *const usize = @ptrCast(@alignCast(from));
            if (pointer.* == 0) return null;
            if (comptime isSlice(o.child) and !isText(o.child)) return read(o.child, from, memory);
            return read(o.child, @ptrFromInt(pointer.*), memory);
        },
        .pointer => |p| {
            // A string has no cap.
            const header: *const [2]usize = @ptrCast(@alignCast(from));
            const ptr, const len = header.*;
            if (len == 0) return &.{};
            if (comptime isSame(p.child, .read)) return @as([*]p.child, @ptrFromInt(ptr))[0..len];
            const items = memory.?.create(p.child, len);
            const start: [*]const u8 = @ptrFromInt(ptr);
            for (items, 0..) |*item, i| item.* = read(p.child, start + i * sizeOf(p.child), memory);
            return items;
        },
        .@"struct" => |s| {
            var value: T = undefined;
            inline for (s.field_names, s.field_types, 0..) |name, F, i| {
                @field(value, name) = read(F, from + comptime offsetOf(T, i), memory);
            }
            return value;
        },
        else => comptime unreachable,
    }
}

/// Writes value for Go. memory is null if needsMemory is false.
pub fn write(comptime T: type, value: *const T, to: [*]u8, memory: ?*Memory) void {
    if (comptime isSame(T, .write)) {
        @as(*align(alignOf(T)) T, @ptrCast(@alignCast(to))).* = value.*;
        return;
    }
    switch (@typeInfo(T)) {
        .int => write(Int(T), &@as(Int(T), value.*), to, memory),
        .@"enum" => |e| write(e.tag_type, &@backingInt(value.*), to, memory),
        .array => |a| for (value, 0..) |*item, i| write(a.child, item, to + i * sizeOf(a.child), memory),
        .optional => |o| {
            const pointer: *usize = @ptrCast(@alignCast(to));
            if (comptime isSlice(o.child) and !isText(o.child)) {
                if (value.*) |*slice| return write(o.child, slice, to, memory);
                @as(*Slice, @ptrCast(@alignCast(to))).* = .{ .ptr = 0, .len = 0, .cap = 0 };
            } else if (value.*) |*child| {
                const copy = memory.?.createBytes(1, comptime @max(sizeOf(o.child), 1));
                write(o.child, child, copy, memory);
                pointer.* = @intFromPtr(copy);
            } else pointer.* = 0;
        },
        .pointer => |p| {
            const len = value.len;
            const start = if (len == 0)
                @intFromPtr(&empty)
            else if (comptime isSame(p.child, .write))
                @intFromPtr(value.ptr)
            else blk: {
                const items = memory.?.createBytes(len, comptime sizeOf(p.child));
                for (value.*, 0..) |*item, i| write(p.child, item, items + i * comptime sizeOf(p.child), memory);
                break :blk @intFromPtr(items);
            };
            if (comptime isText(T)) {
                @as(*[2]usize, @ptrCast(@alignCast(to))).* = .{ start, len };
            } else {
                @as(*Slice, @ptrCast(@alignCast(to))).* = .{ .ptr = start, .len = len, .cap = len };
            }
        },
        .@"struct" => |s| {
            inline for (s.field_names, s.field_types, 0..) |name, F, i| {
                write(F, &@field(value, name), to + comptime offsetOf(T, i), memory);
            }
        },
        else => comptime unreachable,
    }
}

/// Describes T's type in Go, as strings that each end with a 0. readValueType
/// in values.go, at the repository's root, reads them.
pub fn describe(comptime T: type) []const u8 {
    return describeIn(T, &.{});
}

fn describeIn(comptime T: type, comptime outer: []const type) []const u8 {
    @setEvalBranchQuota(branch_quota);
    if (T == usize) return "uint\x00";
    if (T == isize) return "int\x00";
    if (isText(T)) return "string\x00";
    return switch (@typeInfo(T)) {
        .bool => "bool\x00",
        .int => |i| std.fmt.comptimePrint("{s}int{d}\x00", .{ if (i.signedness == .unsigned) "u" else "", @bitSizeOf(Int(T)) }),
        .float => |f| std.fmt.comptimePrint("float{d}\x00", .{f.bits}),
        .@"enum" => |e| blk: {
            var text: []const u8 = "enum\x00" ++ @typeName(T) ++ "\x00" ++ describeIn(e.tag_type, outer) ++
                std.fmt.comptimePrint("{d}\x00", .{e.field_names.len});
            for (e.field_names, e.field_values) |name, value| text = text ++ name ++ "\x00" ++ std.fmt.comptimePrint("{d}\x00", .{value});
            break :blk text;
        },
        .array => |a| std.fmt.comptimePrint("array\x00{d}\x00", .{a.len}) ++ describeIn(a.child, outer),
        .optional => |o| (if (isSlice(o.child) and !isText(o.child)) "" else "optional\x00") ++ describeIn(o.child, outer),
        .pointer => |p| "slice\x00" ++ describeIn(p.child, outer),
        .@"struct" => |s| blk: {
            if (s.layout == .@"packed") break :blk std.fmt.comptimePrint("uint{d}\x00", .{@bitSizeOf(T)});
            for (outer) |O| if (O == T) break :blk "outer\x00" ++ @typeName(T) ++ "\x00";
            var text: []const u8 = "struct\x00" ++ @typeName(T) ++ "\x00" ++
                std.fmt.comptimePrint("{d}\x00{d}\x00", .{ sizeOf(T), s.field_names.len });
            for (s.field_names, s.field_types, 0..) |name, F, i| {
                text = text ++ name ++ "\x00" ++ std.fmt.comptimePrint("{d}\x00", .{offsetOf(T, i)}) ++ describeIn(F, outer ++ .{T});
            }
            break :blk text;
        },
        else => unreachable,
    };
}
