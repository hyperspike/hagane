from enum import Enum

PREFIX = "shop"
ORDERS_TOPIC = PREFIX + ".orders"
PAYMENTS_TOPIC = f"{PREFIX}.payments"
NIGHTLY = "0 3 * * *"
TASK_NAME = "app.charge"
HOUR = 3
TWICE = "a"
TWICE = "b"


class Topics:
    REFUNDS = "refunds"


class Queues(str, Enum):
    MAIL = "mail"
