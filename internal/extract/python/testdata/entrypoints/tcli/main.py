import typer

from tcli import items, users

app = typer.Typer()
app.add_typer(users.app, name="users")
app.add_typer(items.app)


@app.callback()
def main(verbose: bool = False):
    pass
