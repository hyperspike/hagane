class Item:
    def __init__(self, name, price):
        self.name = name
        self.price = price

    def checkout(self):
        return self.price


def price_of(item: Item) -> int:
    return item.price


def name_of(item):
    return item.name
