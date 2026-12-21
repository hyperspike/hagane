import faust

app = faust.App("demo")
greetings = app.topic("greetings")


@app.agent(greetings)
async def greet(stream):
    async for g in stream:
        print(g)


@app.timer(interval=10.0)
async def beat():
    pass


@app.crontab("0 * * * *")
async def hourly():
    pass
