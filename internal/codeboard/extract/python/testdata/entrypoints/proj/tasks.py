from celery import shared_task

from proj import celery_app
from proj.celery import app


@app.task
def cleanup():
    """Delete expired sessions."""


@app.task(name="billing.charge", queue="billing")
def charge(order_id):
    pass


@shared_task
def notify(user_id):
    pass


@celery_app.task(bind=True)
def via_reexport(self):
    pass
