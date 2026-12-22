import { describe, it, expect, beforeEach } from "vitest";
import { total, reset } from "./cart";

describe("Cart", () => {
  beforeEach(() => {
    reset();
  });

  it("sums items", () => {
    expect(total([1, 2])).toBe(3);
  });

  describe.each([[1], [2]])("with %i", (n) => {
    it.only(`counts ${n}`, () => {});
    it("handles one", () => {
      total([n]);
    });
  });

  it(`is empty`, () => {
    expect(total([])).toBe(0);
  });
});

test.skip("top level", async () => {});
