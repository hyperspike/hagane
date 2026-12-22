import queue

from aiokafka import AIOKafkaConsumer
from confluent_kafka import Consumer
from kafka import KafkaConsumer

from .config import ORDERS_TOPIC


def handle(msg):
    pass


class OrderService:
    def __init__(self):
        self.consumer = KafkaConsumer(ORDERS_TOPIC, bootstrap_servers="kafka:9092")
        self.other = queue.Queue()

    def run(self):
        for msg in self.consumer:
            handle(msg)

    def drain(self):
        self.other.poll()


class AsyncService:
    TOPIC = "invoices"

    async def start(self):
        self.consumer = AIOKafkaConsumer(bootstrap_servers="kafka:9092")
        self.consumer.subscribe([self.TOPIC])
        await self.consumer.start()

    async def loop(self):
        handle(await self.consumer.getone())
        async for m in self.consumer:
            handle(m)


class Polling:
    def subscribe_all(self):
        self.c.subscribe(["ledger"])

    def setup(self):
        self.c = Consumer({"group.id": "ledger"})

    def step(self):
        return self.c.poll(0.5)


class NotKafka:
    def __init__(self):
        self.consumer = queue.Queue()

    def run(self):
        for m in self.consumer:
            handle(m)
        self.consumer.poll()
