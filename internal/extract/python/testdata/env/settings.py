"""Settings from the environment."""
import os
from os import environ

TOKEN = os.environ["APP_TOKEN"]


class Config:
    url = os.getenv("APP_URL", "http://localhost")

    def debug(self):
        return environ.get("APP_DEBUG") == "1"


def export():
    os.environ["APP_CHILD"] = "1"
    del os.environ["APP_OLD"]


def computed(name):
    return os.environ[name]


def test_url(monkeypatch):
    monkeypatch.setenv("APP_URL", "http://x")
