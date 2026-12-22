import queue

from rq import Queue


class Jobs:
    def enqueue(self, f):
        pass

    def cron(self, spec, func):
        pass


jobs = Jobs()
local_q = queue.Queue()


def task():
    pass


def go(q: Queue):
    jobs.enqueue(task)
    jobs.cron("* * * * *", func=task)
    local_q.enqueue(task)
    q.enqueue(task)
