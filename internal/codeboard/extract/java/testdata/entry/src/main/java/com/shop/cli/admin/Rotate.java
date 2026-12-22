package com.shop.cli.admin;

import java.util.concurrent.Callable;
import picocli.CommandLine.*;

@Command(name = "rotate")
public class Rotate implements Callable<Integer> {
    public Integer call() {
        return 0;
    }
}
