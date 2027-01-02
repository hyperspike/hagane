import { test } from "node:test";
import assert from "node:assert/strict";
import { EDGE, MAX_SPEED, SLOP, edgeSpeed, wandered } from "./touchDrag.ts";

test("a press that stays within the slop is held still", () => {
  assert.equal(wandered(0, 0), false);
  assert.equal(wandered(SLOP, 0), false);
  assert.equal(wandered(0, -SLOP), false);
  assert.equal(wandered(SLOP, 1), true);
  assert.equal(wandered(6, 6), true);
});

test("edge scrolling: none in the middle, faster nearer an edge", () => {
  assert.equal(edgeSpeed(500, 0, 1000), 0);
  assert.equal(edgeSpeed(EDGE, 0, 1000), 0);
  assert.equal(edgeSpeed(1000 - EDGE, 0, 1000), 0);
  assert.equal(edgeSpeed(0, 0, 1000), -MAX_SPEED);
  assert.equal(edgeSpeed(1000, 0, 1000), MAX_SPEED);
  const near = edgeSpeed(5, 0, 1000);
  const far = edgeSpeed(40, 0, 1000);
  assert.ok(near < far && far < 0, `${near} ${far}`);
  assert.ok(edgeSpeed(995, 0, 1000) > edgeSpeed(960, 0, 1000));
});

test("edge scrolling: offset scrollers, past their edges, and tiny ones", () => {
  assert.equal(edgeSpeed(210, 200, 600), -Math.ceil((MAX_SPEED * 38) / EDGE));
  assert.equal(edgeSpeed(100, 200, 600), -MAX_SPEED);
  assert.equal(edgeSpeed(700, 200, 600), MAX_SPEED);
  // 40 pixels high: two bands of 20.
  assert.ok(edgeSpeed(5, 0, 40) < 0);
  assert.ok(edgeSpeed(35, 0, 40) > 0);
  assert.equal(edgeSpeed(0, 0, 0), 0);
});
