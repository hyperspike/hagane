from confluent_kafka import Consumer
from kafka import KafkaConsumer


def handle(msg):
    pass


def consume_orders():
    consumer = KafkaConsumer("orders", bootstrap_servers="kafka:9092")
    for msg in consumer:
        handle(msg)


def consume_payments():
    c = Consumer({"group.id": "payments"})
    c.subscribe(["payments", "refunds"])
    while True:
        handle(c.poll(1.0))


def builds_only():
    return KafkaConsumer("unused")
