package com.shop.nostream;

import java.util.function.Consumer;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;

// Spring Cloud Stream is not a dependency of this module (only its BOM
// is imported), so a Consumer bean is an ordinary bean.
@Configuration
public class Beans {
    @Bean
    public Consumer<String> sink() {
        return m -> {};
    }
}
