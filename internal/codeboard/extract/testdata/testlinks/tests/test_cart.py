from shop.cart import Cart, total


def test_total_empty():
    assert total([]) == 0


class TestCart:
    def test_add(self):
        Cart().add(1)
