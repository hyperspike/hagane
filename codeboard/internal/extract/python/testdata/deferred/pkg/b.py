import typing

from pkg import a

if typing.TYPE_CHECKING:
    pass
else:
    from pkg import c


class B:
    def go(self):
        a.run(self)
