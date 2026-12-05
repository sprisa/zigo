//! Cloning, in a tree that only exists here.
const std = @import("std");

pub const Error = error{ FileNotFound, InsideItself, InvalidPath, PathAlreadyExists, WrongType };

const Kind = enum { file, directory, socket };

const existing = std.StaticStringMap(Kind).initComptime(.{
    .{ "/project", .directory },
    .{ "/project/main.go", .file },
    .{ "/run/agent", .socket },
    .{ "/caf\xff", .file },
});

/// Checks what cloning src to dst would, as clonefile does.
pub fn clone(src: []const u8, dst: []const u8) Error!void {
    for ([_][]const u8{ src, dst }) |path| {
        if (path.len == 0 or std.mem.findScalar(u8, path, 0) != null) return error.InvalidPath;
    }
    const kind = existing.get(src) orelse return error.FileNotFound;
    if (kind == .socket) return error.WrongType;
    if (existing.has(dst)) return error.PathAlreadyExists;
    if (kind == .directory and std.mem.startsWith(u8, dst, src) and dst[src.len] == '/') return error.InsideItself;
}
