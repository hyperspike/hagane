import kopf


@kopf.on.create("zalando.org", "v1", "kopfexamples")
@kopf.on.update("zalando.org", "v1", "kopfexamples")
def reconcile(spec, **_):
    pass


@kopf.on.delete("pods")
def gone(**_):
    pass


@kopf.timer("kopfexamples", interval=60)
def ping(**_):
    pass
