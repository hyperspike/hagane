#include "shop/cart.hpp"

TEST(CartTest, Adds) {
    shop::Cart c;
    c.add(shop::Item{1});
}
