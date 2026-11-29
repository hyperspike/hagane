package com.shop

import io.kotest.core.spec.style.FunSpec
import io.kotest.core.spec.style.StringSpec
import io.kotest.core.spec.style.BehaviorSpec

class CartSpec : FunSpec({
    val cart = Cart("spec")
    beforeTest { Cart.empty() }
    context("cart") {
        test("adds items") { cart.add(Item("a", 1)) }
    }
})

class TotalSpec : StringSpec({
    "totals" { Cart("t").total() }
})

class CheckoutSpec : BehaviorSpec() {
    init {
        Given("a cart") {
            When("checked out") {
                Then("it is discounted") { checkout(Cart("c")) }
            }
        }
    }
}
