import shop.cart
from shop import Cart as C
from shop.items import *


def main():
    c = C()
    c.add(Item("x", 1))
    shop.cart.Cart().total()
    c.checkout()
    print(len([]))


if __name__ == "__main__":
    main()
