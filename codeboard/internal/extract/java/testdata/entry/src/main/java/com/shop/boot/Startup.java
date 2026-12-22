package com.shop.boot;

import org.springframework.boot.CommandLineRunner;
import org.springframework.boot.ApplicationRunner;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;

public class Startup implements CommandLineRunner {
    public void run(String... args) {}
}

@Configuration
class Seeds {
    @Bean
    CommandLineRunner seed() {
        return args -> {};
    }

    @Bean
    ApplicationRunner other() {
        return args -> {};
    }
}
