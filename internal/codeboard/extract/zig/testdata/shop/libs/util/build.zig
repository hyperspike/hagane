const std = @import("std");

pub fn build(b: *std.Build) void {
    _ = b.addModule("util", .{ .root_source_file = b.path("src/util.zig") });
}
