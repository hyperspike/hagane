"""Definitions inside compound statements."""
import sys
from typing import TYPE_CHECKING

if TYPE_CHECKING:
    from collections import OrderedDict

try:
    import _speedups
except ImportError:
    def fast_path():
        return slow_path()
else:
    class Accelerated:
        pass
finally:
    CLEANED = True

if sys.platform == "win32":
    def slow_path():
        return 1
elif sys.platform == "darwin":
    def slow_path():
        return 2
else:
    def slow_path():
        return 3

with open(__file__):
    class InWith:
        pass

for _ in range(1):
    def in_loop():
        pass

match sys.version_info.major:
    case 3:
        class Three:
            if TYPE_CHECKING:
                def typed(self):
                    pass
            else:
                def untyped(self):
                    fast_path()


def outer():
    if True:
        def inner():
            pass
    return inner
