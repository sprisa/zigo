//! Builds the C and Zig halves of this library as one static library.
const std = @import("std");

pub fn build(b: *std.Build) void {
    const module = b.createModule(.{
        .root_source_file = b.path("src/z.zig"),
        .target = b.standardTargetOptions(.{}),
        .optimize = b.standardOptimizeOption(.{}),
        .pic = true,
        .stack_protector = false,
        .sanitize_c = .off,
    });
    module.addCSourceFile(.{ .file = b.path("src/c.c"), .flags = &.{ "-std=c11", "-ffunction-sections" } });
    b.installArtifact(b.addLibrary(.{ .name = "byvalue", .linkage = .static, .root_module = module }));
}
