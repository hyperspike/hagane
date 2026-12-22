import typer

app = typer.Typer()


@app.callback()
def items():
    pass


@app.command("list")
def list_items():
    pass
