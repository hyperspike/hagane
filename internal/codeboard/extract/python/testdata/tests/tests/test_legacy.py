import unittest

from shop.cart import total


class TotalTest(unittest.TestCase):
    def setUp(self):
        self.items = []

    def test_zero(self):
        self.assertEqual(total(self.items), 0)
