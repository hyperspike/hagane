import pytest


@pytest.fixture
def client(client):
    # Overrides the outer client, which it requests.
    return client
