from celery import Celery
from celery.schedules import crontab

app = Celery("proj")

app.conf.beat_schedule = {
    "cleanup-nightly": {
        "task": "proj.tasks.cleanup",
        "schedule": crontab(hour=3, minute=0),
    },
    "charge": {"task": "billing.charge", "schedule": 30.0},
    "missing": {"task": "proj.tasks.nothing", "schedule": 60.0},
}
