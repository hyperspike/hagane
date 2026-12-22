from datetime import datetime, timedelta

from redis import Redis
from rq import Queue
from rq.decorators import job
from rq_scheduler import Scheduler

from app.config import Queues
from rqapp.queues import high

redis = Redis()
default_q = Queue(connection=redis)
low = Queue("low", connection=redis)
scheduler = Scheduler(queue_name="cron", connection=redis)


def send_email(to):
    pass


def resize(img):
    pass


def report():
    pass


def cleanup():
    pass


def later():
    pass


@job("mail", connection=redis)
def notify(user):
    pass


@job(high)
def urgent():
    pass


def view():
    low.enqueue(send_email, "a@b.c")
    default_q.enqueue_call(func=resize, args=(1,))
    Queue(Queues.MAIL.value, connection=redis).enqueue("rqapp.jobs.report")
    high.enqueue(cleanup)
    q = Queue("local", connection=redis)
    q.enqueue_in(timedelta(minutes=5), later)
    scheduler.cron("0 3 * * *", func=report)
    scheduler.schedule(scheduled_time=datetime.utcnow(), func=cleanup, interval=60)
    scheduler.enqueue_at(datetime(2030, 1, 1), later)


class Svc:
    def __init__(self):
        self.q = Queue("svc", connection=redis)

    def go(self):
        self.q.enqueue(self.work)

    def work(self):
        pass
