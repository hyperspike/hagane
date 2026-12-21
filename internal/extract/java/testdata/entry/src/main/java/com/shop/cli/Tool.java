package com.shop.cli;

import com.shop.cli.admin.Admin;
import picocli.CommandLine;
import picocli.CommandLine.Command;

@Command(name = "tool", subcommands = {Admin.class, CommandLine.HelpCommand.class})
public class Tool implements Runnable {
    public void run() {}
}
