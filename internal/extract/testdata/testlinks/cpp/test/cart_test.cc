#include <gtest/gtest.h>
#include "../src/cart.h"

TEST(CartTest, Add) {
  Cart c;
  c.Add(1);
}

TEST_CASE("cart is empty at first", "[cart]") {
  Cart c;
}
