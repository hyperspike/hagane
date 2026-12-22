package com.shop.legacy;

import com.shop.Cart;

public class Ledger {
    public static void record(String id) {
        Cart cart = Cart.Companion.empty();
        cart.add(null, 1);
    }
}
