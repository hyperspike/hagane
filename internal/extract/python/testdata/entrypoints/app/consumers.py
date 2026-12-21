import dramatiq
import faust
from apscheduler.schedulers.background import BackgroundScheduler
from celery import shared_task
from confluent_kafka import Consumer
from django.conf import settings
from kafka import KafkaConsumer

from app import REEXPORTED_TOPIC
from . import config
from .config import ORDERS_TOPIC, Queues, Topics

LOCAL = "audit"


def handle(msg):
    pass


def consume_orders():
    c = KafkaConsumer(ORDERS_TOPIC)
    for m in c:
        handle(m)


def consume_module():
    c = KafkaConsumer(config.PAYMENTS_TOPIC, LOCAL)
    for m in c:
        handle(m)


def consume_subscribed():
    c = Consumer({"group.id": "x"})
    c.subscribe([Topics.REFUNDS, REEXPORTED_TOPIC])
    handle(c.poll(1.0))


def consume_unknown(topic):
    c = KafkaConsumer(topic, config.TWICE, settings.KAFKA_TOPIC)
    for m in c:
        handle(m)


@shared_task(name=config.TASK_NAME, queue=Queues.MAIL.value)
def charge():
    pass


@dramatiq.actor(actor_name=LOCAL)
def audit():
    pass


stream = faust.App("stream")
orders = stream.topic(ORDERS_TOPIC)


@stream.agent(orders)
async def on_order(s):
    async for o in s:
        handle(o)


@stream.crontab(config.NIGHTLY)
async def nightly():
    pass


scheduler = BackgroundScheduler()


def tick():
    pass


scheduler.add_job(tick, "cron", hour=config.HOUR)

beat_schedule = {
    "charge": {"task": config.TASK_NAME, "schedule": config.HOUR},
}
