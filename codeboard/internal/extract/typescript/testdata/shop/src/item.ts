import { Priced } from "./lib/money.js";

export abstract class Base {
  describe(): string {
    return "base";
  }
}

export class Item extends Base implements Priced {
  constructor(private cents: number) {
    super();
  }

  price(): number {
    return this.cents;
  }

  label = (): string => this.describe();
}

export default Item;
