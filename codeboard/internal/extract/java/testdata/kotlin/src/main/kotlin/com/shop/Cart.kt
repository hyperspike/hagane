package com.shop

import com.shop.legacy.Ledger
import com.shop.util.Pricer
import com.shop.util.format
import com.shop.util.Money as Cash

/**
 * A cart of items.
 * @property id the cart's id
 */
@Audited
data class Cart(val id: String, private val items: MutableList<Item> = mutableListOf()) : Base(id), Priced {
    private val pricer = Pricer()

    companion object {
        /** An empty cart. */
        fun empty(): Cart = Cart("none")
        const val MAX = 10
    }

    init {
        audit("created")
    }

    constructor(n: Int) : this(n.toString())

    /** Adds an item. */
    fun add(item: Item, count: Int = 1): Int {
        items.add(item)
        recompute()
        val q = pricer.quote(this)
        q.round()
        Ledger.record(id)
        Cash.of(count)
        format(total())
        return items.size
    }

    override fun total(): Int = items.sumOf { it.price }

    private fun recompute() {
        val home = System.getenv("SHOP_HOME")
        Helper.assist(home)
    }

    enum class State { IDLE, BUSY }
}

interface Priced {
    fun total(): Int
}

@Target(AnnotationTarget.CLASS)
annotation class Audited

open class Base(val name: String) {
    fun audit(what: String) {}
}

object Helper {
    fun assist(x: String?) {}
}

data class Item(val name: String, val price: Int)

fun Cart.discount(pct: Int): Int = total() * pct / 100

typealias Carts = List<Cart>

fun checkout(cart: Cart): Int {
    cart.discount(5)
    Cart.empty().apply { add(Item("x", 1)) }
    with(cart) { recompute2() }
    cart.let { it.total() }
    val ref = Cart::add
    return Cart.MAX
}

private fun Cart.recompute2() {}
