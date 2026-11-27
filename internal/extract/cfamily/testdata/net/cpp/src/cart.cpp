#include "shop/cart.hpp"
#include "internal.h"

namespace {
int helper() { return 1; }
}

namespace shop {
Cart::Cart() {}

void Cart::add(const Item &item) {
    items_.push_back(item);
    recompute();
    helper();
    State s = State::Busy;
    size_ += item.price;
}

int helper2() { return 2; }
}

int shop::Cart::count = 0;

int shop::Cart::total() const { return this->size_ + helper2(); }
