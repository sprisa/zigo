//! Builds SQLite as a static library for zigo.
const std = @import("std");

pub fn build(b: *std.Build) void {
    const target = b.standardTargetOptions(.{});
    const optimize = b.standardOptimizeOption(.{});
    const module = b.createModule(.{
        .target = target,
        .optimize = optimize,
        .link_libc = true,
        .pic = true,
        // On amd64, stack protectors use the thread pointer, which is Go's.
        .stack_protector = false,
        .sanitize_c = .off,
    });
    module.addIncludePath(b.dependency("sqlite", .{}).path("."));
    // What SQLite's configure script would find in musl, but not in every
    // macOS that zigo supports: strchrnul is only in 15.4 and later. macOS's
    // fdatasync does not do what SQLite needs, and SQLite uses malloc_size
    // there without being told to.
    if (target.result.os.tag == .linux) {
        for ([_][]const u8{ "HAVE_FDATASYNC", "HAVE_MALLOC_USABLE_SIZE", "HAVE_STRCHRNUL" }) |name| module.addCMacro(name, "1");
    }
    module.addCSourceFile(.{ .file = b.path("src/sqlite.c"), .flags = &.{
        "-std=gnu99",
        "-ffunction-sections",
        "-fdata-sections",

        // Package sqlite uses each connection from one goroutine at a time,
        // so connections need no locks. Separate connections are still safe
        // to use in parallel.
        "-DSQLITE_THREADSAFE=2",
        // Counting the memory in use takes a global lock for every
        // allocation.
        "-DSQLITE_DEFAULT_MEMSTATUS=0",
        "-DSQLITE_USE_ALLOCA",
        "-DSQLITE_OMIT_DEPRECATED",
        "-DSQLITE_OMIT_PROGRESS_CALLBACK",
        // There is no dynamic loader to load extensions with.
        "-DSQLITE_OMIT_LOAD_EXTENSION",
        // In WAL mode, sync at checkpoints rather than every commit. Still
        // safe from corruption; a power failure can undo recent commits.
        // mattn/go-sqlite3 does the same.
        "-DSQLITE_DEFAULT_WAL_SYNCHRONOUS=1",

        // What it would find in both.
        "-DHAVE_GMTIME_R=1",
        "-DHAVE_ISNAN=1",
        "-DHAVE_LOCALTIME_R=1",
        "-DHAVE_USLEEP=1",
        "-DHAVE_UTIME=1",

        "-DSQLITE_ENABLE_COLUMN_METADATA",
        "-DSQLITE_ENABLE_DBSTAT_VTAB",
        "-DSQLITE_ENABLE_FTS3",
        "-DSQLITE_ENABLE_FTS3_PARENTHESIS",
        "-DSQLITE_ENABLE_FTS5",
        "-DSQLITE_ENABLE_GEOPOLY",
        "-DSQLITE_ENABLE_MATH_FUNCTIONS",
        "-DSQLITE_ENABLE_RTREE",
        "-DSQLITE_ENABLE_STAT4",
    } });
    b.installArtifact(b.addLibrary(.{ .name = "sqlite3", .linkage = .static, .root_module = module }));
}
