import pytest


@pytest.fixture
def db():
    return "root db"


@pytest.fixture
def client(db):
    return db


@pytest.fixture(autouse=True)
def clean():
    yield
