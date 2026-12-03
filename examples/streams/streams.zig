//! A log parser, whose entries Go reads as a stream: Zig parses many of them
//! in each call, rather than one.
const std = @import("std");
const zigo = @import("zigo");

const gpa = std.heap.smp_allocator;

const Level = enum(u8) { info = 1, warning = 2, failure = 3 };

/// A line of the log.
const Entry = struct {
    line: u32,
    level: Level,
    source: []const u8,
    message: []const u8,
};

/// Parses lines such as "2 disk: almost full": a level, a source and a
/// message.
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
        const source = parts.next() orelse return error.MissingSource;
        return .{
            .line = p.line,
            .level = std.enums.fromInt(Level, level) orelse return error.UnknownLevel,
            .source = std.mem.trimEnd(u8, source, ":"),
            .message = parts.rest(),
        };
    }
};

comptime {
    // Makes a Go function, Parse, that returns an iterator of the entries.
    zigo.stream("parse", Parser, .{});
}

/// Puts a parser of a copy of text in out. It returns false if there is no
/// memory.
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
