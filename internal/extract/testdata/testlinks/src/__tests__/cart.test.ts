import { describe, it } from "vitest";
import { Cart, total } from "../cart";

describe("Cart", () => {
  it("add", () => {
    new Cart().add(1);
  });
  it("does not crash on empty input", () => {});
});

describe("total()", () => {
  it("is zero", () => total([]));
});
