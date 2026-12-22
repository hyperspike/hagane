import Item from "./item";
import * as money from "@lib/money";
import type { Priced } from "@lib/money";

export namespace Cart {
  export function total(items: Priced[]): number {
    // NOTE: totals are in cents.
    return items.reduce((s, i) => s + i.price(), 0);
  }
}

export class Basket {
  items: Item[] = [];

  add(i: Item) {
    this.items.push(i);
    return this;
  }

  show() {
    return money.format(Cart.total(this.items)) + money.CURRENCY;
  }
}

export function overloaded(a: string): string;
export function overloaded(a: number): number;
export function overloaded(a: any) {
  return a;
}
