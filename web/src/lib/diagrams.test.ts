import { test } from "node:test";
import assert from "node:assert/strict";
import { heightOf } from "./diagrams.ts";

test("heightOf takes only a sane number from a frame", () => {
  assert.equal(heightOf({ type: "hagane-mermaid", height: 240.4 }), 240);
  assert.equal(heightOf({ type: "hagane-mermaid", height: 1e9 }), 5000);
  assert.equal(heightOf({ type: "hagane-mermaid", height: -5 }), 16);
  assert.equal(heightOf({ type: "hagane-mermaid", height: "300px" }), undefined);
  assert.equal(heightOf({ type: "hagane-mermaid", height: Number.NaN }), undefined);
  assert.equal(heightOf({ type: "other", height: 100 }), undefined);
});
