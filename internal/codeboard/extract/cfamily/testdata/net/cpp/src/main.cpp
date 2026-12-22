#include "shop/cart.hpp"

using namespace shop;

int main() {
    Cart c;
    c.add(Item{3});
    Cart *p = new Cart();
    return c.total() + Cart::count;
}
