class Registry:
    def command(self, *a):
        return lambda f: f

    def group(self, *a):
        return lambda f: f

    def task(self, f):
        return f

    def add_job(self, *a, **kw):
        pass


registry = Registry()
worker = Registry()


@registry.command()
def not_command():
    pass


@registry.group()
def fake_group():
    pass


@fake_group.command()
def fake_sub():
    pass


@worker.task
def not_task():
    pass


def work():
    pass


worker.add_job(work, "interval", minutes=1)


@registry.callback()
def not_callback():
    pass
