package com.shop.cli.admin;

import picocli.CommandLine;

@CommandLine.Command(name = "admin", subcommands = Rotate.class)
public class Admin {
    @CommandLine.Command(name = "purge")
    void purge() {}
}
