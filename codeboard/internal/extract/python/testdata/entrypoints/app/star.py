from kafka import KafkaConsumer

from .config import *


def consume_star():
    for m in KafkaConsumer(ORDERS_TOPIC):
        print(m)
