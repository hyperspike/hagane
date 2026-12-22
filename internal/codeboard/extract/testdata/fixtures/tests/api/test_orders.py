import pytest


@pytest.fixture
def order():
    return {}


def test_create(client, order, tmp_path):
    pass


@pytest.mark.usefixtures("db")
def test_list():
    pass


class TestRefund:
    @pytest.fixture
    def order(self):
        return {"refund": True}

    @pytest.fixture(autouse=True)
    def login(self):
        pass

    def setup_method(self):
        pass

    def test_refund(self, order):
        pass


def test_outside(order):
    pass
