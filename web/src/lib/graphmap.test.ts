import { test } from "node:test";
import assert from "node:assert/strict";
import { colourSlots, fit, HitGrid, nodeRadius, zoomAt } from "./graphmap.ts";

test("colourSlots colours the largest three, by community", () => {
  const slots = colourSlots([{ id: 7 }, { id: 2 }, { id: 9 }, { id: 4 }]);
  assert.deepEqual([...slots], [
    [7, 0],
    [2, 1],
    [9, 2],
  ]);
  assert.equal(slots.get(4), undefined);
});

test("fit centres the nodes and keeps them inside", () => {
  const nodes = [
    { x: -10, y: 0, degree: 1 },
    { x: 10, y: 5, degree: 1 },
  ];
  const v = fit(nodes, 220, 120, 10);
  assert.equal(v.k, 10); // 200 / 20 wide, 100 / 5 tall: width wins
  for (const n of nodes) {
    const sx = n.x * v.k + v.tx;
    const sy = n.y * v.k + v.ty;
    assert.ok(sx >= 10 && sx <= 210 && sy >= 0 && sy <= 120, `${sx},${sy}`);
  }
  assert.deepEqual(fit([], 100, 50), { k: 1, tx: 50, ty: 25 });
});

test("zoomAt keeps the point under the pointer still", () => {
  const v = { k: 2, tx: 5, ty: -3 };
  const z = zoomAt(v, 3, 40, 60);
  const before = { x: (40 - v.tx) / v.k, y: (60 - v.ty) / v.k };
  assert.equal(z.k, 6);
  assert.ok(Math.abs(before.x * z.k + z.tx - 40) < 1e-9);
  assert.ok(Math.abs(before.y * z.k + z.ty - 60) < 1e-9);
  assert.equal(zoomAt(v, 1e9, 0, 0, 0.1, 10).k, 10);
});

test("HitGrid finds the nearest node within the radius, across cells", () => {
  const nodes = [
    { x: 0, y: 0, degree: 1 },
    { x: 9.5, y: 0, degree: 1 },
    { x: 10.5, y: 0, degree: 1 },
  ];
  const g = new HitGrid(nodes, 10);
  assert.equal(g.nearest(10.2, 0, 2), 2);
  assert.equal(g.nearest(9.8, 0, 2), 1);
  assert.equal(g.nearest(5, 0, 2), -1);
  assert.equal(g.nearest(0.5, 0.5, 2), 0);
});

test("nodeRadius grows with degree, within bounds", () => {
  assert.equal(nodeRadius(0, 1), 2);
  assert.ok(nodeRadius(100, 1) > nodeRadius(4, 1));
  assert.equal(nodeRadius(1e6, 100), 14);
});
