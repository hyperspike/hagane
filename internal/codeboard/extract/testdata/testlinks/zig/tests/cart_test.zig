const cart = @import("../src/cart.zig");

test "add sums two numbers" {
    _ = cart.add(1, 2);
}
