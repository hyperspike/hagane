#include "shop/cart.hpp"

class CartFixture {
protected:
    shop::Cart cart_;
};

TEST_F(CartFixture, Totals) {
    cart_.total();
}

TEST(CartTest, Adds) {
    shop::Cart c;
    c.add(shop::Item{1});
}
