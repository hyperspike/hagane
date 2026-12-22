from dataclasses import dataclass
from enum import Enum


class Color(Enum):
    RED = 1
    GREEN = 2
    _ignore_ = ["x"]


@dataclass
class Point:
    x: int
    y: int = 0
    __slots__ = ()


class Counter:
    limit = 10

    def __init__(self, start):
        self.count = start
        self.first, self.last = None, None

    def bump(self):
        self.count += 1
        if self.count > self.limit:
            self.reset()
        return Color.RED

    def reset(self):
        self.count = 0
        self.extra = []
        self.extra.append(1)

    @staticmethod
    def make(other):
        other.count = 5


class Child(Counter):
    def show(self):
        return self.count


def origin():
    return Point.x
