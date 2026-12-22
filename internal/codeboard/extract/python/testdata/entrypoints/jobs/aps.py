from apscheduler.schedulers.background import BackgroundScheduler

scheduler = BackgroundScheduler()


def tick():
    pass


scheduler.add_job(tick, "interval", minutes=5, id="tick")
scheduler.add_job(tick, "date", run_date="2030-01-01")


@scheduler.scheduled_job("cron", day_of_week="mon-fri", hour=17)
def report():
    pass


class Svc:
    def __init__(self):
        self.scheduler = BackgroundScheduler()
        self.scheduler.add_job(self.refresh, "cron", hour=1)

    def refresh(self):
        pass
