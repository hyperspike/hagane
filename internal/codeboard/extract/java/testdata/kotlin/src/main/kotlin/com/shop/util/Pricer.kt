package com.shop.util

class Pricer {
    fun quote(target: Any): Quote = Quote(1)
}

class Quote(val value: Int) {
    fun round(): Int = value
}

object Money {
    fun of(cents: Int): String = cents.toString()
}

fun format(cents: Int): String = Money.of(cents)
