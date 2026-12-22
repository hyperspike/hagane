package com.pets.legacy;

import retrofit2.http.GET;
import retrofit2.http.Path;

public interface StockApi {
    @GET("/stock/{sku}")
    Object stock(@Path("sku") String sku);
}
