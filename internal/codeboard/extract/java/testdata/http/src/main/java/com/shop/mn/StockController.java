package com.shop.mn;

@Controller("/stock")
public class StockController {
    @Get("/{sku}")
    public String get(String sku) {
        return sku;
    }
}
