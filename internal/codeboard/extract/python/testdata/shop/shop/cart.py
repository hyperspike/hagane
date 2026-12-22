"""Carts."""
lazy import json
from dataclasses import dataclass

from .items import Item, price_of
from . import items

MAX_ITEMS = 10


class Base:
    def describe(self):
        return "base"


@dataclass
class Cart(Base):
    """A shopping cart.

    Holds lines.
    """

    def __init__(self):
        self.lines: list[Item] = []

    def add(self, item: Item) -> None:
        # NOTE: duplicates are allowed on purpose.
        if len(self.lines) >= MAX_ITEMS:
            raise ValueError("full")
        self.lines.append(item)

    def total(self) -> int:
        return sum(price_of(i) for i in self.lines)

    def dump(self):
        return json.dumps([items.name_of(i) for i in self.lines]) + self.describe()

    @property
    def size(self):
        return len(self.lines)

    @size.setter
    def size(self, v):
        self.reset()

    def reset(self):
        self.lines = []
