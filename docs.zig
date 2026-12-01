//! Finds the doc comments for a library's functions and errors. zigo runs it
//! with a file of strings that each end with a 0:
//!
//! - how many modules there are;
//! - each module, as modules.zig lists them, with the library's first;
//! - each function: "function", the name of its declaration in the library's
//!   file, or nothing, then the file, line and name that its debug info has;
//! - each type: "type", then the same, but with nothing first.
//!
//! It prints records of 4 strings that also end with a 0. The second is the
//! index of the function or type, or nothing:
//!
//! - function or type, its index, nothing, and its comment;
//! - parameter, its function's index, its name, and nothing, in order;
//! - name, its type's index, the name of its first public declaration in the
//!   library's file, and nothing;
//! - field, its type's index, its name, and its comment;
//! - error, the index of a function whose return type has it, its name, and
//!   its comment there;
//! - set, nothing, the name of an error in a public error set in the
//!   library's file, and its comment there.
//!
//! It only looks in the modules' own files, so not in Zig's standard library.
//! This cannot run code, as the compiler does, so it ignores anything that
//! needs that, rather than guess.
const std = @import("std");
const Allocator = std.mem.Allocator;
const Ast = std.zig.Ast;
const Node = Ast.Node;

const Import = struct { name: []const u8, module: usize };
const Module = struct { path: []const u8, imports: []const Import };

const File = struct {
    /// Where imports are relative to, which is not always where its real path
    /// is.
    dir: []const u8,
    module: usize,
    tree: Ast,
};

/// A declaration, container or expression.
const Place = struct { file: *const File, node: Node.Index };

/// Comments, by the error's name.
const Errors = std.StringArrayHashMapUnmanaged([]const u8);

/// Declarations can refer to themselves.
const max_depth = 100;

pub fn main(init: std.process.Init) !void {
    const arena = init.arena.allocator();
    const args = try init.minimal.args.toSlice(arena);
    const input = try std.Io.Dir.cwd().readFileAlloc(init.io, args[1], arena, .unlimited);
    var fields = std.mem.splitScalar(u8, input, 0);

    const modules = try arena.alloc(Module, try std.fmt.parseInt(usize, fields.next().?, 10));
    for (modules) |*m| {
        m.path = fields.next().?;
        var imports: std.ArrayList(Import) = .empty;
        while (true) {
            const name = fields.next().?;
            if (name.len == 0) break;
            try imports.append(arena, .{ .name = name, .module = try std.fmt.parseInt(usize, fields.next().?, 10) });
        }
        m.imports = imports.items;
    }
    var finder: Finder = .{ .arena = arena, .io = init.io, .modules = modules };
    try finder.readFiles();
    const library = finder.files.get(try finder.realPath(modules[0].path) orelse return) orelse return;

    var buffer: [4096]u8 = undefined;
    var stdout = std.Io.File.stdout().writer(init.io, &buffer);
    const out = &stdout.interface;

    var index: usize = 0;
    while (fields.next()) |kind| : (index += 1) {
        const decl = fields.next() orelse break;
        const path = fields.next().?;
        const line = try std.fmt.parseInt(usize, fields.next().?, 10);
        const name = fields.next().?;
        if (std.mem.eql(u8, kind, "type")) {
            try finder.printType(out, index, library, path, line, name);
        } else {
            try finder.printFunction(out, index, library, decl, path, line, name);
        }
    }

    var errors: Errors = .empty;
    for (library.tree.rootDecls()) |node| {
        const v = library.tree.fullVarDecl(node) orelse continue;
        if (v.visib_token == null) continue;
        if (initOf(.{ .file = library, .node = node })) |value| try finder.setErrors(value, &errors, 0);
    }
    for (errors.keys(), errors.values()) |e, text| try out.print("set\x00\x00{s}\x00{s}\x00", .{ e, text });
    try out.flush();
}

/// Returns what a constant or variable is set to.
fn initOf(decl: Place) ?Place {
    const v = decl.file.tree.fullVarDecl(decl.node) orelse return null;
    return .{ .file = decl.file, .node = v.ast.init_node.unwrap() orelse return null };
}

const Finder = struct {
    arena: Allocator,
    io: std.Io,
    modules: []const Module,
    /// By their real paths, as debug info can have another path to a file.
    files: std.StringHashMapUnmanaged(*File) = .empty,

    fn printFunction(
        f: *Finder,
        out: *std.Io.Writer,
        index: usize,
        library: *const File,
        decl_name: []const u8,
        path: []const u8,
        line: usize,
        name: []const u8,
    ) !void {
        const function = try f.functionAt(path, line, name);
        var comment: ?[]const u8 = null;
        var decl = if (decl_name.len > 0) try f.member(.{ .file = library, .node = .root }, decl_name) else null;
        for (0..max_depth) |_| {
            const d = decl orelse break;
            comment = try f.commentOf(d);
            if (comment != null) break;
            decl = try f.declOf(initOf(d) orelse break, 0);
        }
        if (comment == null) {
            if (function) |place| comment = try f.commentOf(place);
        }
        if (comment) |text| try out.print("function\x00{d}\x00\x00{s}\x00", .{ index, text });

        const place = function orelse return;
        const tree = &place.file.tree;
        var buffer: [1]Node.Index = undefined;
        const proto = tree.fullFnProto(&buffer, place.node).?;
        var params = proto.iterate(tree);
        while (params.next()) |p| {
            const param = if (p.name_token) |token| try f.identifier(tree, token) else "_";
            try out.print("parameter\x00{d}\x00{s}\x00\x00", .{ index, param });
        }
        var errors: Errors = .empty;
        try f.returnErrors(place, &errors);
        for (errors.keys(), errors.values()) |e, text| try out.print("error\x00{d}\x00{s}\x00{s}\x00", .{ index, e, text });
    }

    fn printType(
        f: *Finder,
        out: *std.Io.Writer,
        index: usize,
        library: *const File,
        path: []const u8,
        line: usize,
        name: []const u8,
    ) !void {
        const file = f.files.get(try f.realPath(path) orelse return) orelse return;
        const tree = &file.tree;
        const container = try f.containerAt(file, line, name) orelse return;

        // As for functions, a comment in the library's file comes first, and
        // so does its name there.
        var comment: ?[]const u8 = null;
        var has_name = false;
        for (library.tree.rootDecls()) |node| {
            const decl: Place = .{ .file = library, .node = node };
            const v = library.tree.fullVarDecl(node) orelse continue;
            if (v.visib_token == null) continue;
            const value = try f.containerOf(initOf(decl) orelse continue, 0) orelse continue;
            if (value.file != file or value.node != container.node) continue;
            if (!has_name) {
                try out.print("name\x00{d}\x00{s}\x00\x00", .{ index, try f.identifier(&library.tree, v.ast.mut_token + 1) });
                has_name = true;
            }
            if (comment == null) comment = try f.commentOf(decl);
        }
        if (comment == null) comment = if (container.node == .root)
            try f.fileComment(tree)
        else if (declWith(container)) |decl|
            try f.commentOf(decl)
        else
            null;
        if (comment) |text| try out.print("type\x00{d}\x00\x00{s}\x00", .{ index, text });

        var buffer: [2]Node.Index = undefined;
        for (tree.fullContainerDecl(&buffer, container.node).?.ast.members) |node| {
            const field = tree.fullContainerField(node) orelse continue;
            const text = try f.commentBefore(tree, field.firstToken()) orelse continue;
            try out.print("field\x00{d}\x00{s}\x00{s}\x00", .{ index, try f.identifier(tree, field.ast.main_token), text });
        }
    }

    /// Returns the container whose keyword, such as struct, is on a line. If
    /// there are several, it is the one whose declaration has the last part
    /// of its name. A file is a struct too.
    fn containerAt(f: *Finder, file: *const File, line: usize, name: []const u8) !?Place {
        const tree = &file.tree;
        const last = if (std.mem.findScalarLast(u8, name, '.')) |dot| name[dot + 1 ..] else name;
        var found: ?Place = null;
        var named: ?Place = null;
        var count: usize = 0;
        for (0..tree.nodes.len) |i| {
            const node: Node.Index = @fromBackingInt(@as(u32, @intCast(i)));
            var buffer: [2]Node.Index = undefined;
            const c = tree.fullContainerDecl(&buffer, node) orelse continue;
            const place: Place = .{ .file = file, .node = node };
            if (node != .root) {
                if (tree.tokenLocation(0, c.ast.main_token).line + 1 != line) continue;
                if (declWith(place)) |decl| {
                    const v = tree.fullVarDecl(decl.node).?;
                    if (std.mem.eql(u8, try f.identifier(tree, v.ast.mut_token + 1), last)) named = place;
                }
            } else if (line != 1) continue;
            found = place;
            count += 1;
        }
        if (named != null) return named;
        return if (count == 1) found else null;
    }

    /// Returns the declaration whose value is a container.
    fn declWith(container: Place) ?Place {
        const tree = &container.file.tree;
        for (0..tree.nodes.len) |i| {
            const node: Node.Index = @fromBackingInt(@as(u32, @intCast(i)));
            const value = initOf(.{ .file = container.file, .node = node }) orelse continue;
            if (value.node == container.node) return .{ .file = container.file, .node = node };
        }
        return null;
    }

    /// Returns a file's own comment, which is at its start.
    fn fileComment(f: *Finder, tree: *const Ast) !?[]const u8 {
        var text: std.ArrayList(u8) = .empty;
        var token: Ast.TokenIndex = 0;
        while (tree.tokenTag(token) == .container_doc_comment) : (token += 1) {
            try text.appendSlice(f.arena, tree.tokenSlice(token)["//!".len..]);
            try text.append(f.arena, '\n');
        }
        return if (std.mem.trim(u8, text.items, " \t\r\n").len == 0) null else text.items;
    }

    fn realPath(f: *Finder, path: []const u8) !?[]const u8 {
        return std.Io.Dir.cwd().realPathFileAlloc(f.io, path, f.arena) catch |err| switch (err) {
            error.OutOfMemory => return error.OutOfMemory,
            else => return null,
        };
    }

    /// Reads the modules' files.
    fn readFiles(f: *Finder) !void {
        var todo: std.ArrayList(*File) = .empty;
        for (f.modules, 0..) |m, i| {
            try f.readFile(m.path, i, &todo);
            while (todo.pop()) |file| {
                const tree = &file.tree;
                for (tree.tokens.items(.tag), 0..) |tag, t| {
                    if (tag != .builtin or !std.mem.eql(u8, tree.tokenSlice(@intCast(t)), "@import")) continue;
                    if (tree.tokenTag(@intCast(t + 2)) != .string_literal) continue;
                    const name = try f.string(tree.tokenSlice(@intCast(t + 2))) orelse continue;
                    if (!std.mem.endsWith(u8, name, ".zig")) continue;
                    try f.readFile(try std.fs.path.resolve(f.arena, &.{ file.dir, name }), i, &todo);
                }
            }
        }
    }

    /// Reads a file, and adds it to todo. The compiler has already read them
    /// all, so if this cannot, it leaves the file out.
    fn readFile(f: *Finder, path: []const u8, module: usize, todo: *std.ArrayList(*File)) !void {
        const real = try f.realPath(path) orelse return;
        const entry = try f.files.getOrPut(f.arena, real);
        if (entry.found_existing) return;
        const source = std.Io.Dir.cwd().readFileAllocOptions(f.io, real, f.arena, .unlimited, .of(u8), 0) catch |err| switch (err) {
            error.OutOfMemory => return error.OutOfMemory,
            else => {
                _ = f.files.remove(real);
                return;
            },
        };
        const tree = try Ast.parse(f.arena, source, .{});
        if (tree.errors.len > 0) {
            _ = f.files.remove(real);
            return;
        }
        const file = try f.arena.create(File);
        file.* = .{ .dir = std.fs.path.dirname(path) orelse ".", .module = module, .tree = tree };
        entry.value_ptr.* = file;
        try todo.append(f.arena, file);
    }

    /// Returns what a string literal says, or null if it is not valid.
    fn string(f: *Finder, literal: []const u8) !?[]const u8 {
        return std.zig.string_literal.parseAlloc(f.arena, literal) catch |err| switch (err) {
            error.OutOfMemory => return error.OutOfMemory,
            error.InvalidLiteral => return null,
        };
    }

    /// Returns an identifier's name, which can be written as @"name".
    fn identifier(f: *Finder, tree: *const Ast, token: Ast.TokenIndex) ![]const u8 {
        const text = tree.tokenSlice(token);
        if (!std.mem.startsWith(u8, text, "@\"")) return text;
        return try f.string(text[1..]) orelse text;
    }

    /// Returns the function with a name that starts at a line, if there is
    /// only one.
    fn functionAt(f: *Finder, path: []const u8, line: usize, name: []const u8) !?Place {
        if (path.len == 0) return null;
        const file = f.files.get(try f.realPath(path) orelse return null) orelse return null;
        const tree = &file.tree;
        var found: ?Place = null;
        for (0..tree.nodes.len) |i| {
            const node: Node.Index = @fromBackingInt(@as(u32, @intCast(i)));
            var buffer: [1]Node.Index = undefined;
            const proto = tree.fullFnProto(&buffer, node) orelse continue;
            const name_token = proto.name_token orelse continue;
            if (!std.mem.eql(u8, try f.identifier(tree, name_token), name)) continue;
            if (tree.tokenLocation(0, proto.firstToken()).line + 1 != line) continue;
            if (found) |other| {
                // A function's declaration has its prototype as another node.
                if (tree.firstToken(other.node) != tree.firstToken(node)) return null;
            }
            found = .{ .file = file, .node = node };
        }
        return found;
    }

    /// Returns a declaration's comment, or null if it has none.
    fn commentOf(f: *Finder, decl: Place) !?[]const u8 {
        return f.commentBefore(&decl.file.tree, decl.file.tree.firstToken(decl.node));
    }

    fn commentBefore(f: *Finder, tree: *const Ast, token: Ast.TokenIndex) !?[]const u8 {
        var first = token;
        while (first > 0 and tree.tokenTag(first - 1) == .doc_comment) first -= 1;
        var text: std.ArrayList(u8) = .empty;
        for (first..token) |t| {
            try text.appendSlice(f.arena, tree.tokenSlice(@intCast(t))["///".len..]);
            try text.append(f.arena, '\n');
        }
        return if (std.mem.trim(u8, text.items, " \t\r\n").len == 0) null else text.items;
    }

    /// Returns a container's declaration with a name.
    fn member(f: *Finder, container: Place, name: []const u8) !?Place {
        const tree = &container.file.tree;
        var buffer: [2]Node.Index = undefined;
        const decl = tree.fullContainerDecl(&buffer, container.node) orelse return null;
        for (decl.ast.members) |node| {
            var proto_buffer: [1]Node.Index = undefined;
            const token = if (tree.fullVarDecl(node)) |v|
                v.ast.mut_token + 1
            else if (tree.fullFnProto(&proto_buffer, node)) |p|
                p.name_token orelse continue
            else
                continue;
            if (std.mem.eql(u8, try f.identifier(tree, token), name)) return .{ .file = container.file, .node = node };
        }
        return null;
    }

    /// Returns the smallest container that a token is in, and that is smaller
    /// than one that starts at before.
    fn containerAround(file: *const File, token: Ast.TokenIndex, before: ?Ast.TokenIndex) ?Place {
        const tree = &file.tree;
        var found: ?Place = null;
        var found_token: Ast.TokenIndex = 0;
        for (0..tree.nodes.len) |i| {
            const node: Node.Index = @fromBackingInt(@as(u32, @intCast(i)));
            var buffer: [2]Node.Index = undefined;
            if (node == .root or tree.fullContainerDecl(&buffer, node) == null) continue;
            const first = tree.firstToken(node);
            if (first > token or tree.lastToken(node) < token) continue;
            if (before) |b| if (first >= b) continue;
            if (found == null or first > found_token) {
                found = .{ .file = file, .node = node };
                found_token = first;
            }
        }
        return found;
    }

    /// Returns the declaration that an identifier or field access refers to.
    /// Zig does not let a name hide another, so any in scope is the right
    /// one.
    fn declOf(f: *Finder, value: Place, depth: usize) Allocator.Error!?Place {
        if (depth > max_depth) return null;
        const tree = &value.file.tree;
        switch (tree.nodeTag(value.node)) {
            .identifier => {
                const token = tree.nodeMainToken(value.node);
                const name = try f.identifier(tree, token);
                var before: ?Ast.TokenIndex = null;
                while (containerAround(value.file, token, before)) |c| {
                    if (try f.member(c, name)) |decl| return decl;
                    before = tree.firstToken(c.node);
                }
                return f.member(.{ .file = value.file, .node = .root }, name);
            },
            .field_access => {
                const lhs, const name = tree.nodeData(value.node).node_and_token;
                const container = try f.containerOf(.{ .file = value.file, .node = lhs }, depth + 1) orelse return null;
                return f.member(container, try f.identifier(tree, name));
            },
            .grouped_expression => {
                const inner, _ = tree.nodeData(value.node).node_and_token;
                return f.declOf(.{ .file = value.file, .node = inner }, depth + 1);
            },
            else => return null,
        }
    }

    /// Returns the container that an expression is, such as a file.
    fn containerOf(f: *Finder, value: Place, depth: usize) Allocator.Error!?Place {
        if (depth > max_depth) return null;
        const tree = &value.file.tree;
        var buffer: [2]Node.Index = undefined;
        if (tree.fullContainerDecl(&buffer, value.node) != null) return value;
        if (try f.declOf(value, depth + 1)) |decl| {
            return f.containerOf(initOf(decl) orelse return null, depth + 1);
        }
        const params = tree.builtinCallParams(&buffer, value.node) orelse return null;
        const token = tree.nodeMainToken(value.node);
        const builtin = tree.tokenSlice(token);
        if (std.mem.eql(u8, builtin, "@This"))
            return containerAround(value.file, token, null) orelse .{ .file = value.file, .node = .root };
        if (!std.mem.eql(u8, builtin, "@import") or params.len != 1 or tree.nodeTag(params[0]) != .string_literal) return null;
        const name = try f.string(tree.tokenSlice(tree.nodeMainToken(params[0]))) orelse return null;
        const path = if (std.mem.endsWith(u8, name, ".zig"))
            try std.fs.path.resolve(f.arena, &.{ value.file.dir, name })
        else for (f.modules[value.file.module].imports) |i| {
            if (std.mem.eql(u8, i.name, name)) break f.modules[i.module].path;
        } else return null;
        const file = f.files.get(try f.realPath(path) orelse return null) orelse return null;
        return .{ .file = file, .node = .root };
    }

    /// Adds the errors that a function's return type has. There are none if
    /// it is !T, since the compiler finds its errors in the function's body.
    fn returnErrors(f: *Finder, function: Place, errors: *Errors) !void {
        const tree = &function.file.tree;
        var buffer: [1]Node.Index = undefined;
        const proto = tree.fullFnProto(&buffer, function.node).?;
        const node = proto.ast.return_type.unwrap() orelse return;
        if (tree.tokenTag(tree.firstToken(node) - 1) == .bang) return;
        if (tree.nodeTag(node) != .error_union) return;
        const set, _ = tree.nodeData(node).node_and_node;
        try f.setErrors(.{ .file = function.file, .node = set }, errors, 0);
    }

    /// Adds the errors that have comments in an error set. If there are
    /// several for one, Zig uses the one from the left of a ||.
    fn setErrors(f: *Finder, set: Place, errors: *Errors, depth: usize) Allocator.Error!void {
        if (depth > max_depth) return;
        const tree = &set.file.tree;
        switch (tree.nodeTag(set.node)) {
            .error_set_decl => {
                const start, const end = tree.nodeData(set.node).token_and_token;
                for (start..end) |t| {
                    const token: Ast.TokenIndex = @intCast(t);
                    if (tree.tokenTag(token) != .identifier) continue;
                    const comment = try f.commentBefore(tree, token) orelse continue;
                    const entry = try errors.getOrPut(f.arena, try f.identifier(tree, token));
                    if (!entry.found_existing) entry.value_ptr.* = comment;
                }
            },
            .merge_error_sets => {
                const left, const right = tree.nodeData(set.node).node_and_node;
                try f.setErrors(.{ .file = set.file, .node = left }, errors, depth + 1);
                try f.setErrors(.{ .file = set.file, .node = right }, errors, depth + 1);
            },
            .grouped_expression => {
                const inner, _ = tree.nodeData(set.node).node_and_token;
                try f.setErrors(.{ .file = set.file, .node = inner }, errors, depth + 1);
            },
            .identifier, .field_access => {
                const decl = try f.declOf(set, depth + 1) orelse return;
                try f.setErrors(initOf(decl) orelse return, errors, depth + 1);
            },
            else => {},
        }
    }
};
