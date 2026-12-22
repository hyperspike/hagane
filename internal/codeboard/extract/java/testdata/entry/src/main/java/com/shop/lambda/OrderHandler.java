package com.shop.lambda;

import com.amazonaws.services.lambda.runtime.Context;
import com.amazonaws.services.lambda.runtime.RequestHandler;
import com.amazonaws.services.lambda.runtime.RequestStreamHandler;
import com.amazonaws.services.lambda.runtime.events.SQSEvent;
import java.io.InputStream;
import java.io.OutputStream;
import java.util.Map;

public class OrderHandler implements RequestHandler<SQSEvent, Void> {
    public Void handleRequest(SQSEvent event, Context ctx) {
        process(event);
        return null;
    }

    void process(SQSEvent e) {}
}

class RawHandler implements RequestStreamHandler {
    public void handleRequest(InputStream in, OutputStream out, Context ctx) {}
}

class MapHandler implements RequestHandler<Map<String, Object>, String> {
    public String handleRequest(Map<String, Object> in, Context ctx) {
        return "";
    }
}
