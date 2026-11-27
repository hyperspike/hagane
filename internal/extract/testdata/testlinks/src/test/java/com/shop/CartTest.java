package com.shop;

import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Nested;
import org.junit.jupiter.api.Test;

class CartTest {
    @BeforeEach
    void setUp() {}

    @Test
    void add() { new Cart().add(1); }

    @Test
    void testTotal() {}

    void helper() {}

    @Nested
    class WhenEmpty {
        @Test
        void isEmpty() {}
    }
}
