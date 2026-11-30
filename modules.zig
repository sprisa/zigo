//! Lists the modules that a Zig file imports, from a configuration saved by
//! zig build --print-configuration-path. zigo runs it as:
//!
//!     modules configuration directory file
//!
//! directory is build.zig's. The first library or program whose root module
//! is file says which modules to list, starting with that one. It prints
//! nothing if there is none. Each module is its path, then the name and
//! index of each of its imports, then an empty string. A NUL ends each one.
const std = @import("std");
const Configuration = std.Build.Configuration;
const Module = Configuration.Module;

pub fn main(init: std.process.Init) !void {
    const arena = init.arena.allocator();
    const args = try init.minimal.args.toSlice(arena);
    const file = try std.Io.Dir.cwd().openFile(init.io, args[1], .{});
    const conf = try Configuration.loadFile(arena, init.io, file);
    const dir = args[2];

    const root = for (conf.steps) |step| {
        switch (step.extended.get(conf.extra)) {
            .compile => |compile| {
                if (compile.flags3.kind != .lib and compile.flags3.kind != .exe) continue;
                const source = compile.root_module.get(&conf).root_source_file.unwrap() orelse continue;
                const path = try sourcePath(arena, &conf, dir, source.get(&conf)) orelse continue;
                if (std.mem.eql(u8, path, args[3])) break compile.root_module;
            },
            else => {},
        }
    } else return;

    var buffer: [4096]u8 = undefined;
    var stdout = std.Io.File.stdout().writer(init.io, &buffer);
    const out = &stdout.interface;

    var modules: std.ArrayList(Module.Index) = .empty;
    var names: std.ArrayList([]const u8) = .empty;
    try modules.append(arena, root);
    try names.append(arena, "");
    var i: usize = 0;
    while (i < modules.items.len) : (i += 1) {
        const module = modules.items[i].get(&conf);
        const source = module.root_source_file.unwrap() orelse
            fail("the module \"{s}\" in build.zig has no Zig file", .{names.items[i]});
        const path = try sourcePath(arena, &conf, dir, source.get(&conf)) orelse
            fail("build.zig generates the module \"{s}\", so its file does not exist yet; zigo only supports modules from source files", .{names.items[i]});
        try out.print("{s}\x00", .{path});

        const imports = module.import_table.get(&conf).imports.mal;
        for (imports.items(.name), imports.items(.module)) |import, index| {
            const name = import.slice(&conf);
            // The library gets zigo's own module. Zig rejects unused modules,
            // so leave out this one, and those that only it imports.
            if (i == 0 and std.mem.eql(u8, name, "zigo")) continue;
            const n = std.mem.indexOfScalar(Module.Index, modules.items, index) orelse n: {
                try modules.append(arena, index);
                try names.append(arena, name);
                break :n modules.items.len - 1;
            };
            try out.print("{s}\x00{d}\x00", .{ name, n });
        }
        try out.writeAll("\x00");
    }
    try out.flush();
}

/// Returns the absolute path of a source file, or null if the build
/// generates it.
fn sourcePath(arena: std.mem.Allocator, conf: *const Configuration, dir: []const u8, path: Configuration.LazyPath) !?[]const u8 {
    switch (path) {
        .source_path => |source| {
            // A package's path is relative to dir too, or absolute.
            const package = if (source.owner.get(conf)) |p| p.root_path.slice(conf) else "";
            return try std.fs.path.resolve(arena, &.{ dir, package, source.sub_path.slice(conf) });
        },
        .relative => |relative| {
            if (relative.flags.base != .cwd) return null;
            return try std.fs.path.resolve(arena, &.{ dir, relative.sub_path.slice(conf) });
        },
        .generated => return null,
    }
}

fn fail(comptime format: []const u8, args: anytype) noreturn {
    std.debug.print(format ++ "\n", args);
    std.process.exit(1);
}
