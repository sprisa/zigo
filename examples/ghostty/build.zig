//! Builds libghostty-vt as a static library for zigo.
//!
//! zigo runs this with -Dtarget, -Dcpu and -Doptimize for each platform it
//! supports, then links the library it installs into lib/.
const std = @import("std");

pub fn build(b: *std.Build) void {
    const target = b.standardTargetOptions(.{});
    const optimize = b.standardOptimizeOption(.{});
    const ghostty = b.dependency("ghostty", .{
        .target = target,
        .optimize = optimize,
        // SIMD pulls in C++ dependencies, which zigo has not been tried
        // with.
        .simd = false,
        .@"emit-lib-vt" = true,
    });
    b.installArtifact(ghostty.artifact("ghostty-vt-static"));
}
