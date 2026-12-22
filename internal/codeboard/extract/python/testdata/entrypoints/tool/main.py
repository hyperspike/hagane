import click

from tool import groups
from tool.commands import gc, sync


@click.group()
def tool():
    pass


@tool.group()
def users():
    pass


tool.add_command(sync)
tool.add_command(gc, "collect")
tool.add_command(groups.db)
