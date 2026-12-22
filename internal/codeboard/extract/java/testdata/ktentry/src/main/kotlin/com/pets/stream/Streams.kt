package com.pets.stream

import java.util.function.Consumer
import org.springframework.context.annotation.Bean
import org.springframework.context.annotation.Configuration

@Configuration
class Streams {
    @Bean
    fun pets(): (String) -> Unit = { handle(it) }

    @Bean
    fun audit(): Consumer<String> = Consumer { }

    @Bean
    fun clock(): () -> String = { "tick" }

    // () -> Unit supplies nothing.
    @Bean
    fun noop(): () -> Unit = {}

    fun handle(s: String) {}
}
