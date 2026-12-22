const std = @import("std");
const Cart = @import("cart");

test "a new cart is empty" {
    const c = Cart.init();
    try std.testing.expect(c.total_cents == 0);
}
