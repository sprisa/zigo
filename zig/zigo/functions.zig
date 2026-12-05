//! Makes the library's normal Zig functions callable from Go.
//!
//! Go cannot call these itself: Zig can pass their values in any way, and only
//! Zig knows what an error is called. So each gets a C function, which takes
//! values that zigo can already pass, and calls it. A hidden description,
//! which functions.go at the repository's root reads, has what the C
//! function's debug info does not. As for streams, the linker leaves it out
//! of the image.
//!
//! This file's directory puts its functions in the zigo namespace, which Zig
//! stack traces leave out.
const std = @import("std");
const builtin = @import("builtin");
const zigo = @import("../zigo.zig");
const values = @import("values.zig");
const Memory = values.Memory;
const io = @import("io.zig");

/// The most parameters the C function can have.
const max_params = 12;

/// Makes each pub fn in lib, a Zig file, callable from Go. That includes
/// those from elsewhere, such as pub const f = other.f. Others cannot be
/// called from Go, and have a description that says why.
pub fn exportFunctions(comptime lib: type) void {
    @setEvalBranchQuota(10_000_000);
    const handles = comptime handleTypes(lib);
    var needs_memory = false;
    for (@typeInfo(lib).@"struct".decl_names) |name| {
        if (isFunction(lib, name) and exportFunction(name, @field(lib, name), handles)) needs_memory = true;
    }
    if (needs_memory) @export(&Memory.freeChunks, .{ .name = "zigo_free_memory" });
}

/// Whether lib's name is a function that this file can call. Others are
/// either an export fn, which zigo finds without this, or a C function that
/// lib only declares.
fn isFunction(comptime lib: type, comptime name: [:0]const u8) bool {
    return switch (@typeInfo(@TypeOf(@field(lib, name)))) {
        .@"fn" => |f| switch (f.attrs.@"callconv") {
            .auto, .@"inline" => true,
            else => false,
        },
        else => false,
    };
}

/// Returns the types that lib's functions return pointers to, or put them in
/// what another pointer points to. Go keeps these pointers as they are, to
/// pass them to other functions. It can make other types' values itself.
fn handleTypes(comptime lib: type) []const type {
    var handles: []const type = &.{};
    for (@typeInfo(lib).@"struct".decl_names) |name| {
        if (!isFunction(lib, name)) continue;
        const f = @typeInfo(@TypeOf(@field(lib, name))).@"fn";
        if (f.return_type) |R| {
            if (Pointee(Payload(R))) |T| handles = handles ++ .{T};
        }
        for (f.param_types) |P| {
            if (Pointee(Pointee(P orelse continue) orelse continue)) |T| handles = handles ++ .{T};
        }
    }
    return handles;
}

/// Returns what a pointer or optional pointer points to, or null if T is
/// neither.
fn Pointee(comptime T: type) ?type {
    return switch (@typeInfo(T)) {
        .optional => |o| Pointee(o.child),
        .pointer => |p| if (p.size == .slice) null else p.child,
        else => null,
    };
}

/// How the C function takes a parameter, or returns a result.
const Mode = enum {
    /// As it is, or as Passed says.
    direct,
    /// Not at all: it is zigo's allocator.
    allocator,
    /// Not at all: it is the call's std.Io, which has Go's context.
    io,
    /// As an integer, which has its own type in Go.
    @"enum",
    /// As a pointer to a Go value, for values.zig to convert.
    value,
    /// The same, or null.
    optional,
    /// For a pointer to a struct, as a pointer to Go's. values.zig converts
    /// the struct, and what it is after the call.
    pointer,
    /// The same, for a pointer to const.
    const_pointer,
};

/// Whether the C function has the parameter.
fn isPassed(comptime mode: Mode) bool {
    return mode != .allocator and mode != .io;
}

fn paramMode(comptime T: type, comptime handles: []const type) Mode {
    if (T == std.mem.Allocator) return .allocator;
    if (T == std.Io) return .io;
    if (isZigo(T)) return .direct;
    if (structPointer(T, handles)) |p| return if (p.attrs.@"const") .const_pointer else .pointer;
    if (values.problem(T, .read) != null) return .direct;
    return switch (@typeInfo(T)) {
        .@"enum" => .@"enum",
        .pointer => |p| if (values.isText(T) or values.isSame(p.child, .read) and isScalar(p.child)) .direct else .value,
        .optional => |o| if (values.isSlice(o.child) and !values.isText(o.child)) .value else .optional,
        .array => .value,
        .@"struct" => |s| if (s.layout == .@"packed") .direct else .value,
        else => .direct,
    };
}

fn resultMode(comptime T: type, comptime out: bool) Mode {
    if (isZigo(T) or values.problem(T, .write) != null) return .direct;
    return if (out) .value else if (@typeInfo(T) == .@"enum") .@"enum" else .direct;
}

/// Whether T is zigo.String or a zigo.Slice.
fn isZigo(comptime T: type) bool {
    return T == zigo.String or std.mem.startsWith(u8, @typeName(T), "zigo.Slice(");
}

fn isScalar(comptime T: type) bool {
    return switch (@typeInfo(T)) {
        .bool, .int, .float => true,
        else => false,
    };
}

/// Returns a pointer, or an optional one, to one struct that Go can make.
fn structPointer(comptime T: type, comptime handles: []const type) ?std.lang.Type.Pointer {
    const p = switch (@typeInfo(T)) {
        .optional => |o| return if (@typeInfo(o.child) == .optional) null else structPointer(o.child, handles),
        .pointer => |p| p,
        else => return null,
    };
    if (p.size != .one or p.attrs.@"volatile" or p.attrs.@"allowzero" or @typeInfo(p.child) != .@"struct") return null;
    if (p.attrs.@"addrspace") |space| if (space != .generic) return null;
    if (p.attrs.@"align") |n| if (n > @alignOf(p.child)) return null;
    if (@typeInfo(p.child).@"struct".layout == .@"packed" or isZigo(p.child)) return null;
    for (handles) |H| if (H == p.child) return null;
    if (values.problem(p.child, .read) != null) return null;
    if (!p.attrs.@"const" and values.problem(p.child, .write) != null) return null;
    return p;
}

/// Makes a function callable from Go, and returns whether calls use Memory.
fn exportFunction(comptime name: [:0]const u8, comptime function: anytype, comptime handles: []const type) bool {
    if (functionProblem(@typeInfo(@TypeOf(function)).@"fn", handles)) |reason| {
        exportDescription(name, "skip\x00" ++ name ++ "\x00" ++ reason ++ "\x00");
        return false;
    }
    const W = Wrapper(function, handles);
    const A = W.params;
    const call = switch (A.len) {
        0 => &struct {
            fn call() callconv(.c) W.Result {
                return W.run(.{});
            }
        }.call,
        1 => &struct {
            fn call(a: A[0]) callconv(.c) W.Result {
                return W.run(.{a});
            }
        }.call,
        2 => &struct {
            fn call(a: A[0], b: A[1]) callconv(.c) W.Result {
                return W.run(.{ a, b });
            }
        }.call,
        3 => &struct {
            fn call(a: A[0], b: A[1], c: A[2]) callconv(.c) W.Result {
                return W.run(.{ a, b, c });
            }
        }.call,
        4 => &struct {
            fn call(a: A[0], b: A[1], c: A[2], d: A[3]) callconv(.c) W.Result {
                return W.run(.{ a, b, c, d });
            }
        }.call,
        5 => &struct {
            fn call(a: A[0], b: A[1], c: A[2], d: A[3], e: A[4]) callconv(.c) W.Result {
                return W.run(.{ a, b, c, d, e });
            }
        }.call,
        6 => &struct {
            fn call(a: A[0], b: A[1], c: A[2], d: A[3], e: A[4], f: A[5]) callconv(.c) W.Result {
                return W.run(.{ a, b, c, d, e, f });
            }
        }.call,
        7 => &struct {
            fn call(a: A[0], b: A[1], c: A[2], d: A[3], e: A[4], f: A[5], g: A[6]) callconv(.c) W.Result {
                return W.run(.{ a, b, c, d, e, f, g });
            }
        }.call,
        8 => &struct {
            fn call(a: A[0], b: A[1], c: A[2], d: A[3], e: A[4], f: A[5], g: A[6], h: A[7]) callconv(.c) W.Result {
                return W.run(.{ a, b, c, d, e, f, g, h });
            }
        }.call,
        9 => &struct {
            fn call(a: A[0], b: A[1], c: A[2], d: A[3], e: A[4], f: A[5], g: A[6], h: A[7], i: A[8]) callconv(.c) W.Result {
                return W.run(.{ a, b, c, d, e, f, g, h, i });
            }
        }.call,
        10 => &struct {
            fn call(a: A[0], b: A[1], c: A[2], d: A[3], e: A[4], f: A[5], g: A[6], h: A[7], i: A[8], j: A[9]) callconv(.c) W.Result {
                return W.run(.{ a, b, c, d, e, f, g, h, i, j });
            }
        }.call,
        11 => &struct {
            fn call(a: A[0], b: A[1], c: A[2], d: A[3], e: A[4], f: A[5], g: A[6], h: A[7], i: A[8], j: A[9], k: A[10]) callconv(.c) W.Result {
                return W.run(.{ a, b, c, d, e, f, g, h, i, j, k });
            }
        }.call,
        12 => &struct {
            fn call(a: A[0], b: A[1], c: A[2], d: A[3], e: A[4], f: A[5], g: A[6], h: A[7], i: A[8], j: A[9], k: A[10], l: A[11]) callconv(.c) W.Result {
                return W.run(.{ a, b, c, d, e, f, g, h, i, j, k, l });
            }
        }.call,
        else => unreachable,
    };
    @export(call, .{ .name = "zigo_function_" ++ name });
    exportDescription(name, W.description(name));
    // Where zigo finds the function in a Debug build's debug info.
    if (builtin.mode == .debug)
        @export(&W.source, .{ .name = "zigo_source_" ++ name, .visibility = .hidden });
    return W.has_memory;
}

fn exportDescription(comptime name: []const u8, comptime text: []const u8) void {
    const S = struct {
        const description = text[0..text.len].*;
    };
    @export(&S.description, .{ .name = "zigo_schema_function_" ++ name, .visibility = .hidden });
}

fn Wrapper(comptime function: anytype, comptime handles: []const type) type {
    const info = @typeInfo(@TypeOf(function)).@"fn";
    const Return = info.return_type.?;
    const fails = canFail(Return);
    // Without an error, or ? if it is the result's.
    const Value = ResultValue(Return);
    const optional = isOptional(Return);
    const has_out = hasOut(Return);
    const result_mode = resultMode(Value, has_out);

    const modes: [info.param_types.len]Mode = blk: {
        var list: [info.param_types.len]Mode = undefined;
        for (info.param_types, &list) |T, *mode| mode.* = paramMode(T.?, handles);
        break :blk list;
    };
    const passed_count = passedCount(info, handles);

    return struct {
        /// Whether the C function's last parameter is the Memory to use.
        const has_memory = needsMemory(info, handles);

        /// Whether it can have tasks, which can share its allocator.
        const has_io = std.mem.findScalar(Mode, &modes, .io) != null;

        /// What the C function takes. After the function's own parameters, if
        /// has_out, is where to put the result.
        const params: [passed_count]type = blk: {
            @setEvalBranchQuota(10_000_000);
            var list: [passed_count]type = undefined;
            var n: usize = 0;
            for (info.param_types, modes) |T, mode| {
                if (!isPassed(mode)) continue;
                list[n] = switch (mode) {
                    .allocator, .io => unreachable,
                    .direct, .@"enum" => Passed(T.?),
                    .value => [*]const u8,
                    .optional, .const_pointer => ?[*]const u8,
                    .pointer => ?[*]u8,
                };
                n += 1;
            }
            if (has_out) {
                list[n] = if (result_mode == .value) [*]u8 else *Passed(Value);
                n += 1;
            }
            if (has_memory) list[n] = *Memory;
            break :blk list;
        };

        /// What the C function returns. If the function can fail, it is the
        /// address of the error's name. Otherwise, or without an error, it
        /// is null_result if the result is null, or 0.
        const Result = if (fails or optional) usize else if (has_out) void else Passed(Value);
        const null_result = 1;

        const source: *const anyopaque = @ptrCast(&function);

        /// The index in params of a parameter.
        fn passedIndex(comptime param: usize) usize {
            var n: usize = 0;
            for (modes[0..param]) |mode| n += @intFromBool(isPassed(mode));
            return n;
        }

        /// The struct that a pointer parameter points to.
        fn Struct(comptime param: usize) type {
            return Pointee(info.param_types[param].?).?;
        }

        /// Whether a pointer parameter's struct is a copy.
        fn isCopied(comptime param: usize) bool {
            return isCopy(info.param_types[param].?, modes[param]);
        }

        /// Whether the copies are in Memory. Otherwise, they are in Copies.
        const keep_copies = keepsCopies(info, handles);

        const Copies = @Tuple(&blk: {
            var list: [info.param_types.len]type = undefined;
            for (&list, modes, 0..) |*T, mode, i| {
                T.* = switch (mode) {
                    .pointer, .const_pointer => if (keep_copies or !isCopied(i)) void else Struct(i),
                    else => void,
                };
            }
            break :blk list;
        });

        inline fn run(passed: anytype) Result {
            const memory: ?*Memory = if (has_memory) passed[passed.len - 1] else null;
            var args: std.meta.ArgsTuple(@TypeOf(function)) = undefined;
            var copies: Copies = undefined;
            inline for (info.param_types, modes, 0..) |P, mode, i| {
                const T = P.?;
                if (mode == .allocator) {
                    args[i] = if (has_io) io.sharedAllocator(memory.?) else memory.?.allocator();
                    continue;
                }
                if (mode == .io) {
                    args[i] = io.current();
                    continue;
                }
                const v = passed[comptime passedIndex(i)];
                args[i] = switch (mode) {
                    .allocator, .io => comptime unreachable,
                    .direct => fromGo(T, v),
                    .@"enum" => values.enumFromGo(T, v),
                    .value => values.read(T, v, memory),
                    .optional => if (v) |from| values.read(@typeInfo(T).optional.child, from, memory) else null,
                    .pointer, .const_pointer => if (v) |from| blk: {
                        if (comptime !isCopied(i)) break :blk @ptrCast(@alignCast(from));
                        const copy = if (keep_copies) &memory.?.create(Struct(i), 1)[0] else &copies[i];
                        copy.* = values.read(Struct(i), from, memory);
                        break :blk copy;
                    } else if (@typeInfo(T) == .optional)
                        null
                    else
                        @panic(std.fmt.comptimePrint("parameter {d} is nil, but it is not optional", .{i + 1})),
                };
            }
            // If it were inlined, Zig stack traces would not have it.
            const result = @call(.never_inline, function, args);
            // These can have changed even if it failed.
            inline for (modes, 0..) |mode, i| {
                if (mode != .pointer) continue;
                if (comptime !isCopied(i)) continue;
                if (passed[comptime passedIndex(i)]) |to| {
                    const copy: *const Struct(i) = if (@typeInfo(info.param_types[i].?) == .optional) args[i].? else args[i];
                    values.write(Struct(i), copy, to, memory);
                }
            }
            const payload = if (fails) result catch |err| return @intFromPtr(@errorName(err).ptr) else result;
            const value = if (optional) payload orelse return null_result else payload;
            if (!has_out) return if (fails) 0 else toGo(Value, value);
            const to = passed[comptime passedIndex(info.param_types.len)];
            if (result_mode == .value) values.write(Value, &value, to, memory) else to.* = toGo(Value, value);
            return if (Result == usize) 0 else {};
        }

        /// Strings that each end with a 0. readFunction in functions.go, at
        /// the repository's root, reads them.
        fn description(comptime name: []const u8) []const u8 {
            @setEvalBranchQuota(10_000_000);
            // What must be the same on every platform.
            var types_text: []const u8 = "";
            for (info.param_types) |T| types_text = types_text ++ describe(T.?) ++ ", ";
            types_text = types_text ++ describe(Payload(Return));
            var text: []const u8 = std.fmt.comptimePrint("function\x00{s}\x00{s}\x00{}\x00{}\x00{}\x00{}\x00{}\x00", .{
                name, types_text, fails, has_out, optional, has_memory, canBeCanceled(Return),
            });
            const names: []const [:0]const u8 = if (fails)
                @typeInfo(@typeInfo(Return).error_union.error_set).error_set.error_names orelse &.{}
            else
                &.{};
            text = text ++ std.fmt.comptimePrint("{d}\x00", .{names.len});
            for (names) |n| text = text ++ n ++ "\x00";
            text = text ++ std.fmt.comptimePrint("{d}\x00", .{modes.len});
            for (info.param_types, modes) |T, mode| {
                text = text ++ @tagName(mode) ++ "\x00" ++ switch (mode) {
                    .direct, .allocator, .io => "",
                    .@"enum", .value => values.describe(T.?),
                    .optional => values.describe(@typeInfo(T.?).optional.child),
                    .pointer, .const_pointer => values.describe(Pointee(T.?).?),
                };
            }
            return text ++ @tagName(result_mode) ++ "\x00" ++ if (result_mode == .direct) "" else values.describe(Value);
        }
    };
}

fn canFail(comptime T: type) bool {
    return @typeInfo(T) == .error_union;
}

/// Whether it can return error.Canceled.
fn canBeCanceled(comptime T: type) bool {
    if (!canFail(T)) return false;
    for (@typeInfo(@typeInfo(T).error_union.error_set).error_set.error_names orelse return true) |name| {
        if (std.mem.eql(u8, name, "Canceled")) return true;
    }
    return false;
}

fn Payload(comptime T: type) type {
    return if (canFail(T)) @typeInfo(T).error_union.payload else T;
}

/// Whether Go's function returns whether there is a value. Optional pointers
/// can be null themselves.
fn isOptional(comptime Return: type) bool {
    return @typeInfo(Payload(Return)) == .optional and Pointee(Payload(Return)) == null;
}

fn ResultValue(comptime Return: type) type {
    return if (isOptional(Return)) @typeInfo(Payload(Return)).optional.child else Payload(Return);
}

/// Whether the C function returns a result through a pointer: if its own has
/// something else, or it is too large. Zig's debug info does not always have
/// the types of structs that it returns.
fn hasOut(comptime Return: type) bool {
    const Value = ResultValue(Return);
    return switch (@typeInfo(Value)) {
        .void => false,
        .@"struct", .@"union", .array => true,
        .pointer => |p| p.size == .slice or canFail(Return),
        else => canFail(Return) or isOptional(Return),
    };
}

/// Whether a parameter with this mode is a pointer to a copy of Go's struct,
/// as Zig lays it out in another way.
fn isCopy(comptime T: type, comptime mode: Mode) bool {
    return switch (mode) {
        .pointer => !values.isSame(Pointee(T).?, .read) or !values.isSame(Pointee(T).?, .write),
        .const_pointer => !values.isSame(Pointee(T).?, .read),
        else => false,
    };
}

/// Whether the copies that pointers point to must last until Go has copied
/// the results. A result, or a struct that the function changes, can point
/// into them: Zig code can return part of an array in a struct that it has a
/// pointer to. Its caller normally has the struct, and here, that is Go.
fn keepsCopies(comptime f: std.lang.Type.Fn, comptime handles: []const type) bool {
    const Value = ResultValue(f.return_type.?);
    var copies = false;
    var points = resultMode(Value, hasOut(f.return_type.?)) == .value and values.hasPointers(Value);
    for (f.param_types) |T| {
        const mode = paramMode(T.?, handles);
        if (isCopy(T.?, mode)) copies = true;
        if (mode == .pointer and values.hasPointers(Pointee(T.?).?)) points = true;
    }
    return copies and points;
}

fn needsMemory(comptime f: std.lang.Type.Fn, comptime handles: []const type) bool {
    if (keepsCopies(f, handles)) return true;
    for (f.param_types) |T| switch (paramMode(T.?, handles)) {
        .direct, .@"enum", .io => {},
        .allocator => return true,
        .value, .optional => if (values.needsMemory(T.?, .read)) return true,
        .pointer, .const_pointer => |mode| {
            const S = Pointee(T.?).?;
            if (values.needsMemory(S, .read) or mode == .pointer and values.needsMemory(S, .write)) return true;
        },
    };
    const Value = ResultValue(f.return_type.?);
    return resultMode(Value, hasOut(f.return_type.?)) == .value and values.needsMemory(Value, .write);
}

/// How many parameters the C function has.
fn passedCount(comptime f: std.lang.Type.Fn, comptime handles: []const type) usize {
    var n: usize = @as(usize, @intFromBool(hasOut(f.return_type.?))) + @intFromBool(needsMemory(f, handles));
    for (f.param_types) |T| n += @intFromBool(isPassed(paramMode(T.?, handles)));
    return n;
}

/// Returns why Go cannot call a function, if it cannot.
fn functionProblem(comptime f: std.lang.Type.Fn, comptime handles: []const type) ?[]const u8 {
    if (f.is_generic) return "it is generic; add a pub fn with concrete types that calls it";
    if (f.attrs.@"callconv" == .@"inline") return "it is inline; remove inline, or add a pub fn that calls it";
    var has_allocator = false;
    for (f.param_types, 1..) |T, i| {
        const mode = paramMode(T.?, handles);
        if (mode == .allocator) has_allocator = true;
        if (mode != .direct) continue;
        if (problem(T.?, .read)) |reason| return std.fmt.comptimePrint("parameter {d}: {s}", .{ i, reason });
    }
    const Value = ResultValue(f.return_type.?);
    if (Value != void and (isOptional(f.return_type.?) or resultMode(Value, hasOut(f.return_type.?)) == .direct)) {
        if (problem(Value, .write)) |reason| return "result: " ++ reason;
    }
    if (has_allocator) {
        const why = ", which could keep memory from its allocator, but zigo frees that after the call; use an allocator of its own for what must last, such as std.heap.smp_allocator";
        for (f.param_types, 1..) |T, i| {
            if (paramMode(T.?, handles) == .direct and canStore(T.?, &.{}))
                return std.fmt.comptimePrint("parameter {d} is a {s}{s}", .{ i, @typeName(T.?), why });
        }
        if (resultMode(Value, hasOut(f.return_type.?)) == .direct and refers(Value, &.{}))
            return "its result is a " ++ @typeName(Value) ++ why;
    }
    // Go gets this as it is, but not the copy.
    if (Value != void and resultMode(Value, hasOut(f.return_type.?)) == .direct) {
        for (f.param_types, 1..) |T, i| {
            if (isCopy(T.?, paramMode(T.?, handles)) and canPointInto(Value, Pointee(T.?).?, &.{}))
                return std.fmt.comptimePrint("its result is a {s}, which could point into parameter {d}, but that is a copy that only lasts for the call; return a copy, made with an allocator parameter", .{ @typeName(Value), i });
        }
    }
    const n = passedCount(f, handles);
    if (n > max_params)
        return std.fmt.comptimePrint("it needs {d} parameters, with those that zigo adds for its result and memory, but can have {d}; pass some of them in a struct", .{ n, max_params });
    return null;
}

/// Whether a pointer in T can point to part of a Struct, going by its type.
fn canPointInto(comptime T: type, comptime Struct: type, comptime outer: []const type) bool {
    for (outer) |O| if (O == T) return false;
    return switch (@typeInfo(T)) {
        .void, .bool, .int, .float, .@"enum" => false,
        .array => |a| canPointInto(a.child, Struct, outer),
        .optional => |o| canPointInto(o.child, Struct, outer),
        // What that points to can only point into the struct if the function
        // kept a pointer to it.
        .pointer => |p| @typeInfo(p.child) == .@"opaque" or contains(Struct, p.child),
        .@"struct" => |s| blk: {
            for (s.field_types) |F| if (canPointInto(F, Struct, outer ++ .{T})) break :blk true;
            break :blk false;
        },
        .@"union" => |u| blk: {
            for (u.field_types) |F| if (canPointInto(F, Struct, outer ++ .{T})) break :blk true;
            break :blk false;
        },
        else => true, // It could be anything.
    };
}

/// Whether a T has a Part in it, or its bytes.
fn contains(comptime T: type, comptime Part: type) bool {
    if (T == Part or Part == u8) return true;
    return switch (@typeInfo(T)) {
        .array => |a| Part == T or contains(a.child, Part) or @typeInfo(Part) == .array and @typeInfo(Part).array.child == a.child,
        .optional => |o| contains(o.child, Part),
        .@"struct" => |s| blk: {
            for (s.field_types) |F| if (contains(F, Part)) break :blk true;
            break :blk false;
        },
        else => false,
    };
}

/// Whether T can refer to other memory.
fn refers(comptime T: type, comptime outer: []const type) bool {
    for (outer) |O| if (O == T) return false;
    return switch (@typeInfo(T)) {
        .void, .bool, .int, .float, .@"enum", .error_set => false,
        .array => |a| refers(a.child, outer),
        .optional => |o| refers(o.child, outer),
        .@"struct" => |s| blk: {
            for (s.field_types) |F| if (refers(F, outer ++ .{T})) break :blk true;
            break :blk false;
        },
        .@"union" => |u| blk: {
            for (u.field_types) |F| if (refers(F, outer ++ .{T})) break :blk true;
            break :blk false;
        },
        else => true,
    };
}

/// Whether a function can use a T to store something that refers to other
/// memory.
fn canStore(comptime T: type, comptime outer: []const type) bool {
    for (outer) |O| if (O == T) return false;
    return switch (@typeInfo(T)) {
        .void, .bool, .int, .float, .@"enum", .error_set => false,
        .array => |a| canStore(a.child, outer),
        .optional => |o| canStore(o.child, outer),
        .pointer => |p| !p.attrs.@"const" and refers(p.child, &.{}) or canStore(p.child, outer ++ .{T}),
        .@"struct" => |s| blk: {
            for (s.field_types) |F| if (canStore(F, outer ++ .{T})) break :blk true;
            break :blk false;
        },
        .@"union" => |u| blk: {
            for (u.field_types) |F| if (canStore(F, outer ++ .{T})) break :blk true;
            break :blk false;
        },
        else => true, // It could be anything.
    };
}

/// Returns why T cannot be passed as Passed says, if it cannot. zigo also
/// checks C structs' fields.
fn problem(comptime T: type, comptime direction: values.Direction) ?[]const u8 {
    const unsupported = @typeName(T) ++ " is not supported";
    if (isZigo(T)) return null;
    const reason = values.problem(T, direction) orelse return null;
    return switch (@typeInfo(T)) {
        .pointer => |p| if (p.size == .slice) reason else null,
        .optional => |o| switch (@typeInfo(o.child)) {
            .pointer => |p| if (p.size == .slice) reason else null,
            else => reason,
        },
        .@"struct" => |s| if (s.layout == .@"extern") null else reason,
        .@"union" => |u| switch (u.layout) {
            .auto => unsupported ++ " yet; use an extern union, or a pointer to it",
            .@"extern" => null,
            .@"packed" => unsupported ++ "; use an extern union",
        },
        else => reason,
    };
}

/// What the C function takes or returns for a T that it passes directly, or
/// for an enum.
fn Passed(comptime T: type) type {
    return switch (@typeInfo(T)) {
        .int => values.Int(T),
        .@"enum" => |e| values.Int(e.tag_type),
        .pointer => |p| if (isFunctionPointer(T))
            *const anyopaque
        else if (p.size != .slice)
            T
        else if (values.isText(T))
            zigo.String
        else
            zigo.Slice(p.child),
        else => T,
    };
}

/// Whether T is a pointer to a function. C functions can only have those to
/// other C functions.
fn isFunctionPointer(comptime T: type) bool {
    return switch (@typeInfo(T)) {
        .pointer => |p| @typeInfo(p.child) == .@"fn",
        else => false,
    };
}

inline fn fromGo(comptime T: type, v: Passed(T)) T {
    return switch (@typeInfo(T)) {
        .int => values.intFromGo(T, v),
        // An empty Go string or slice can have no pointer.
        .pointer => |p| if (comptime isFunctionPointer(T))
            @ptrCast(@alignCast(v))
        else if (p.size != .slice)
            v
        else if (v.len == 0)
            &.{}
        else
            v.ptr[0..v.len],
        else => v,
    };
}

inline fn toGo(comptime T: type, v: T) Passed(T) {
    if (comptime isFunctionPointer(T)) return @ptrCast(v);
    return if (@typeInfo(T) == .@"enum") @backingInt(v) else v;
}

/// Describes a type and how it is passed, so that zigo can tell if it is
/// different on another platform.
fn describe(comptime T: type) []const u8 {
    const name = @typeName(T);
    return switch (@typeInfo(T)) {
        .int, .float => name ++ std.fmt.comptimePrint("({d})", .{@bitSizeOf(T)}),
        .@"enum" => |e| name ++ "(" ++ describe(e.tag_type) ++ ")",
        .array => |a| std.fmt.comptimePrint("[{d}]", .{a.len}) ++ describe(a.child),
        inline .@"struct", .@"union" => |s| blk: {
            if (s.layout != .@"extern") break :blk name;
            var text: []const u8 = name ++ "{";
            for (s.field_names, s.field_types) |field, F| text = text ++ field ++ " " ++ describe(F) ++ "; ";
            break :blk text ++ "}";
        },
        else => name,
    };
}
