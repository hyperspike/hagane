import pytest

from shop.cart import total


def test_total(cart):
    assert total(cart) == 0


@pytest.mark.parametrize("n", [1, 2])
def test_many(n):
    assert total([n]) == n


def setup_module():
    pass


def helper():
    pass


class TestCart:
    def setup_method(self):
        pass

    def test_add(self, cart):
        cart.append(1)

    def not_a_test(self):
        pass

    class TestEmpty:
        def test_empty(self):
            assert total([]) == 0


class Helper:
    def test_ignored(self):
        pass
