from typing import TYPE_CHECKING

from pkg import c

if TYPE_CHECKING:
    from pkg import b


def run(x: "b.B") -> None:
    c.helper()


if __name__ == "__main__":
    import pkg.b
    run(None)
