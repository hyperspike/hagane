package com.shop

import org.junit.jupiter.api.BeforeEach
import org.junit.jupiter.api.Test

class CartTest {
    private lateinit var cart: Cart

    @BeforeEach
    fun setUp() {
        cart = Cart("t")
    }

    @Test
    fun `adds items`() {
        val c = Cart("x")
        c.add(Item("a", 2))
    }
}
