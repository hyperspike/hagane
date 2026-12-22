import { createClient } from "@connectrpc/connect";
import { createPromiseClient } from "@connectrpc/connect";
import { createConnectTransport } from "@connectrpc/connect-web";
import { CartService } from "../gen/shop/v1/cart_pb";
import * as stock from "../gen/shop/v1/cart_connect";

const transport = createConnectTransport({ baseUrl: "/rpc" });
const cart = createClient(CartService, transport);

/** Adds one item. */
export async function addOne() {
  return cart.add({});
}

export class Stock {
  private client = createPromiseClient(stock.StockService, transport);

  reserve() {
    return this.client.reserve({});
  }
}

export const listMethod = CartService.method.list;
