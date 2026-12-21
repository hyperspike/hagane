package com.pets.cli

import java.util.concurrent.Callable
import picocli.CommandLine.Command

@Command(name = "pets", subcommands = [Sub::class])
class Root : Runnable {
    override fun run() {}
}

@Command(name = "sub")
class Sub : Callable<Int> {
    override fun call(): Int = 0
}
