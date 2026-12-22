import click


@click.group()
def cli():
    """The tool."""


@cli.command()
def sync_all():
    pass


@cli.group(name="db")
def database():
    pass


@database.command("migrate")
def run_migrations():
    pass


@click.command()
def version():
    pass


@click.command()
def standalone():
    pass


cli.add_command(standalone, name="tool")
