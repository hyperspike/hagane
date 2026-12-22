package com.shop.fake;

import com.acme.lambda.RequestHandler;
import java.util.function.Consumer;
import org.springframework.context.annotation.Bean;

// A RequestHandler from another package, and a @Bean Consumer outside a
// configuration class.
public class FakeLambda implements RequestHandler<String, String> {
    public String handleRequest(String in, Object ctx) {
        return in;
    }

    @Bean
    public Consumer<String> notHosted() {
        return m -> {};
    }
}
