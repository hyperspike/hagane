package com.shop;

import com.shop.util.Pricer;

class CartTest {
    @Test
    void adds() {
        Cart cart = new Cart(new Pricer());
        cart.add(null, 1);
    }
}
