import typer

app = typer.Typer()


@app.callback()
def users_options():
    pass


@app.command()
def create():
    pass
