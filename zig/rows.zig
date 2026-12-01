//! Streams and bulk input, which pass many rows in each call between Go and
//! Zig. zigo.zig has the API.
//!
//! Each makes two symbols. One is the function Go calls for a batch of rows.
//! The other describes the row's type, for the zigo command (rows.go at the
//! root of its repository). Nothing uses it, and it is
//! hidden, so the linker leaves it out of the image.
const std = @import("std");
const layout = @import("layout.zig");

pub const Options = struct {
    /// The most rows in a batch. With 1, a stream never reads ahead, and bulk
    /// input never waits for more rows, but each row costs a call.
    max_rows: usize = 64,
};

/// What one call reads or writes. It must match batch in rows.go, beside
/// this file.
const Batch = extern struct {
    // What Go sets. A stream also adds to rows_len and text_len.
    rows: [*]u8,
    text: [*]u8,
    /// Where a stream keeps a row whose text did not fit.
    held: *align(8) anyopaque,
    text_size: usize,
    /// A stream stops once it has this much text.
    text_limit: usize,
    max_rows: usize,
    rows_len: usize,
    text_len: usize,

    // What Zig sets.
    status: Status,
    /// How much text the held row has.
    need: usize,
    error_name: [*]const u8,
    error_len: usize,

    const Status = enum(u64) {
        more = layout.rows_more,
        held = layout.rows_held,
        end = layout.rows_end,
        failed = layout.rows_failed,
    };

    fn fail(b: *Batch, err: anyerror) void {
        const name = @errorName(err);
        b.error_name = name.ptr;
        b.error_len = name.len;
        b.status = .failed;
    }
};

comptime {
    std.debug.assert(@sizeOf(Batch) == layout.rows_batch_size);
    std.debug.assert(@offsetOf(Batch, "status") == layout.rows_status_at);
}

pub fn stream(comptime name: []const u8, comptime Iterator: type, comptime options: Options) void {
    const what = "zigo.stream(\"" ++ name ++ "\")";
    const next = switch (@typeInfo(@TypeOf(Iterator.next))) {
        .@"fn" => |f| f,
        else => @compileError(what ++ ": next must be a function"),
    };
    if (next.param_types.len != 1 or next.param_types[0] != *Iterator)
        @compileError(what ++ ": next must have one parameter, a *" ++ @typeName(Iterator));
    const fails = canFail(next.return_type.?);
    const Row = switch (@typeInfo(Payload(next.return_type.?))) {
        .optional => |o| o.child,
        else => @compileError(what ++ ": next must return an optional row, such as ?Row or !?Row"),
    };
    const R = RowType(what, Row);

    const S = struct {
        fn fill(it: *Iterator, b: *Batch) callconv(.c) void {
            const held: *Row = @ptrCast(b.held);
            var rows_len = b.rows_len;
            var text_len = b.text_len;
            defer {
                b.rows_len = rows_len;
                b.text_len = text_len;
            }
            // Go made room for the row, so return it before anything else
            // can change its text.
            if (R.has_text and b.status == .held) {
                b.status = .more;
                R.store(held.*, b.rows + rows_len * R.size, b.text, &text_len);
                rows_len += 1;
                return;
            }
            while (rows_len < b.max_rows) {
                if (R.has_text and text_len >= b.text_limit) break;
                const result = if (fails) Iterator.next(it) catch |err| return b.fail(err) else Iterator.next(it);
                const row = result orelse {
                    b.status = .end;
                    return;
                };
                if (R.has_text) {
                    const need = R.textSize(row);
                    if (need > b.text_size - text_len) {
                        held.* = row;
                        b.need = need;
                        b.status = .held;
                        return;
                    }
                }
                R.store(row, b.rows + rows_len * R.size, b.text, &text_len);
                rows_len += 1;
            }
        }

        const schema = R.schema("stream", name, @typeName(Iterator), next.return_type.?, options).*;
    };
    @export(&S.fill, .{ .name = "zigo_stream_" ++ name });
    @export(&S.schema, .{ .name = "zigo_schema_stream_" ++ name, .visibility = .hidden });
}

pub fn forEach(comptime name: []const u8, comptime function: anytype, comptime options: Options) void {
    const what = "zigo.forEach(\"" ++ name ++ "\")";
    const f = switch (@typeInfo(@TypeOf(function))) {
        .@"fn" => |f| f,
        else => @compileError(what ++ ": want a function"),
    };
    if (f.param_types.len != 2 or f.param_types[0] == null or f.param_types[1] == null)
        @compileError(what ++ ": the function must have two parameters, a pointer and a row");
    const Context = f.param_types[0].?;
    switch (@typeInfo(Context)) {
        .pointer => |p| if (p.size != .one) @compileError(what ++ ": the first parameter must be a pointer to one item"),
        else => @compileError(what ++ ": the first parameter must be a pointer"),
    }
    const fails = canFail(f.return_type.?);
    if (Payload(f.return_type.?) != void) @compileError(what ++ ": the function must return void or !void");
    const Row = f.param_types[1].?;
    const R = RowType(what, Row);
    for (R.fields) |field| {
        if (R.isText(field.type) and field.type != []const u8)
            @compileError(what ++ ": " ++ field.name ++ " must be a []const u8, since Zig cannot write to a Go string, and it does not end with a 0");
    }

    const S = struct {
        fn run(context: Context, b: *Batch) callconv(.c) void {
            for (0..b.max_rows) |i| {
                const row = R.load(b.rows + i * R.size);
                if (fails) {
                    function(context, row) catch |err| {
                        b.rows_len = i;
                        return b.fail(err);
                    };
                } else {
                    function(context, row);
                }
            }
            b.rows_len = b.max_rows;
        }

        const schema = R.schema("each", name, @typeName(@TypeOf(function)), f.return_type.?, options).*;
    };
    @export(&S.run, .{ .name = "zigo_each_" ++ name });
    @export(&S.schema, .{ .name = "zigo_schema_each_" ++ name, .visibility = .hidden });
}

fn canFail(comptime T: type) bool {
    return @typeInfo(T) == .error_union;
}

fn Payload(comptime T: type) type {
    return if (canFail(T)) @typeInfo(T).error_union.payload else T;
}

/// How Row's values are laid out in memory Go uses: as the Go struct with the
/// same fields. Zig can lay out its own structs in any way.
fn RowType(comptime what: []const u8, comptime Row: type) type {
    const info = switch (@typeInfo(Row)) {
        .@"struct" => |s| s,
        else => @compileError(what ++ ": a row must be a struct, not " ++ @typeName(Row)),
    };
    if (info.is_tuple or info.field_names.len == 0)
        @compileError(what ++ ": a row must have named fields");
    if (@alignOf(Row) > 8)
        @compileError(what ++ ": a row cannot need more than 8-byte alignment");

    return struct {
        const Field = struct { name: [:0]const u8, type: type, go: []const u8, offset: usize };

        const fields: [info.field_names.len]Field = blk: {
            var list: [info.field_names.len]Field = undefined;
            var offset: usize = 0;
            for (info.field_names, info.field_types, info.field_attrs, 0..) |name, T, attrs, i| {
                const prefix = what ++ ": " ++ name ++ ": ";
                if (attrs.@"comptime") @compileError(prefix ++ "comptime fields are not supported");
                const go = goType(prefix, T);
                offset = std.mem.alignForward(usize, offset, goAlign(T));
                list[i] = .{ .name = name, .type = T, .go = go, .offset = offset };
                offset += goSize(T);
            }
            break :blk list;
        };

        const size: usize = blk: {
            var alignment: usize = 1;
            for (fields) |f| alignment = @max(alignment, goAlign(f.type));
            const last = fields[fields.len - 1];
            break :blk std.mem.alignForward(usize, last.offset + goSize(last.type), alignment);
        };

        const has_text = blk: {
            for (fields) |f| if (isText(f.type)) break :blk true;
            break :blk false;
        };

        fn isText(comptime T: type) bool {
            return switch (@typeInfo(T)) {
                .pointer => |p| p.size == .slice and p.child == u8,
                else => false,
            };
        }

        fn goType(comptime prefix: []const u8, comptime T: type) []const u8 {
            if (T == usize) return "uint";
            if (T == isize) return "int";
            if (isText(T)) return "string";
            return switch (@typeInfo(T)) {
                .bool => "bool",
                .int => |i| switch (i.bits) {
                    8, 16, 32, 64 => std.fmt.comptimePrint("{s}int{d}", .{ if (i.signedness == .unsigned) "u" else "", i.bits }),
                    else => @compileError(prefix ++ @typeName(T) ++ " is not supported; use an integer of 8, 16, 32 or 64 bits"),
                },
                .float => |f| switch (f.bits) {
                    32, 64 => std.fmt.comptimePrint("float{d}", .{f.bits}),
                    else => @compileError(prefix ++ @typeName(T) ++ " is not supported; use f32 or f64"),
                },
                .@"enum" => |e| goType(prefix ++ "its enum's integer type, ", e.tag_type),
                else => @compileError(prefix ++ @typeName(T) ++ " is not supported; use an integer, bool, float, enum or []const u8"),
            };
        }

        fn goSize(comptime T: type) usize {
            return if (isText(T)) 16 else @sizeOf(T);
        }

        fn goAlign(comptime T: type) usize {
            return if (isText(T)) 8 else @sizeOf(T);
        }

        fn at(comptime T: type, row: [*]u8, comptime offset: usize) *align(1) T {
            return @ptrCast(row + offset);
        }

        fn textSize(row: Row) usize {
            var n: usize = 0;
            inline for (fields) |f| {
                if (comptime isText(f.type)) n +|= @field(row, f.name).len;
            }
            return n;
        }

        /// Writes a row for Go. Text goes in text, and the row has its offset
        /// and length, because Zig must not write pointers into Go's memory.
        fn store(row: Row, to: [*]u8, text: [*]u8, text_len: *usize) void {
            inline for (fields) |f| {
                const value = @field(row, f.name);
                if (comptime isText(f.type)) {
                    @memcpy(text[text_len.*..][0..value.len], value);
                    at([2]usize, to, f.offset).* = .{ text_len.*, value.len };
                    text_len.* += value.len;
                } else {
                    at(f.type, to, f.offset).* = value;
                }
            }
        }

        /// Reads a row from Go. Its text is in Go's strings, which are a
        /// pointer and a length.
        fn load(from: [*]u8) Row {
            var row: Row = undefined;
            inline for (fields) |f| {
                const field = &@field(row, f.name);
                if (comptime isText(f.type)) {
                    const string = at([2]usize, from, f.offset).*;
                    // An empty string's pointer can be 0.
                    field.* = if (string[1] == 0) &.{} else @as([*]const u8, @ptrFromInt(string[0]))[0..string[1]];
                } else if (@typeInfo(f.type) == .@"enum") {
                    const Tag = @typeInfo(f.type).@"enum".tag_type;
                    field.* = std.enums.fromInt(f.type, at(Tag, from, f.offset).*) orelse
                        @panic("the value of " ++ f.name ++ " is not in " ++ @typeName(f.type));
                } else {
                    field.* = at(f.type, from, f.offset).*;
                }
            }
            return row;
        }

        /// Describes the function and its rows, as strings that each end with
        /// a 0. readRowFunc in rows.go, at the repository's root, reads them.
        fn schema(
            comptime kind: []const u8,
            comptime name: []const u8,
            comptime source: []const u8,
            comptime Return: type,
            comptime options: Options,
        ) *const [schemaText(kind, name, source, Return, options).len]u8 {
            return comptime schemaText(kind, name, source, Return, options)[0..];
        }

        fn schemaText(
            comptime kind: []const u8,
            comptime name: []const u8,
            comptime source: []const u8,
            comptime Return: type,
            comptime options: Options,
        ) []const u8 {
            @setEvalBranchQuota(100_000);
            if (options.max_rows == 0) @compileError(what ++ ": max_rows must be at least 1");
            const held = if (has_text) @sizeOf(Row) else 0;
            var text: []const u8 = kind ++ "\x00" ++ name ++ "\x00" ++ source ++ "\x00" ++ @typeName(Row) ++ "\x00" ++
                std.fmt.comptimePrint("{}\x00{d}\x00{d}\x00{d}\x00{d}\x00", .{ canFail(Return), options.max_rows, held, size, fields.len });
            for (fields) |f| text = text ++ f.name ++ "\x00" ++ f.go ++ "\x00" ++ std.fmt.comptimePrint("{d}\x00", .{f.offset});
            const errors: []const [:0]const u8 = if (canFail(Return))
                @typeInfo(@typeInfo(Return).error_union.error_set).error_set.error_names orelse &.{}
            else
                &.{};
            text = text ++ std.fmt.comptimePrint("{d}\x00", .{errors.len});
            for (errors) |e| text = text ++ e ++ "\x00";
            return text;
        }
    };
}
