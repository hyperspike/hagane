import dramatiq


@dramatiq.actor
def send(message):
    pass


@dramatiq.actor(queue_name="emails", actor_name="mail")
def mail_it(address):
    pass
