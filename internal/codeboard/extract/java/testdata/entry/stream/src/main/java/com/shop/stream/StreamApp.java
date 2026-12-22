package com.shop.stream;

import java.util.function.Consumer;
import java.util.function.Function;
import java.util.function.Supplier;
import org.springframework.boot.autoconfigure.SpringBootApplication;
import org.springframework.context.annotation.Bean;

@SpringBootApplication
public class StreamApp {
    @Bean
    public Consumer<String> orders() {
        return m -> record(m);
    }

    @Bean
    public Function<String, String> enrich() {
        return s -> s.trim();
    }

    @Bean
    public Supplier<String> ticks() {
        return () -> "tick";
    }

    // Not in spring.cloud.function.definition, so not bound.
    @Bean
    public Consumer<String> unbound() {
        return m -> {};
    }

    void record(String m) {}
}
