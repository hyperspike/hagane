import pytest


@pytest.fixture
def cart():
    return []


@pytest.fixture(scope="session")
def db():
    return None
