import { test } from "node:test";
import assert from "node:assert/strict";
import type { ProjectField, ProjectItem } from "@/api/types";
import { clearsAsAbsent, lanesOf, moveWrite } from "./projects.ts";
import { cellAt, cellIndex, cellSpec, cellSpecs, columnIndex, gridStep, groupingOf, laneRefusal, laneSet, localRowOf, localRows, relabelled, withLane } from "./swimlanes.ts";

const status = {
  id: "f-status",
  name: "Status",
  data_type: "single_select",
  options: [
    { id: "o-todo", name: "Todo", color: "green", description: "" },
    { id: "o-done", name: "Done", color: "purple", description: "" },
  ],
} as unknown as ProjectField;
const team = {
  id: "f-team",
  name: "Team",
  data_type: "single_select",
  options: [
    { id: "o-web", name: "Web", color: "blue", description: "" },
    { id: "o-api", name: "API", color: "red", description: "" },
  ],
} as unknown as ProjectField;
const points = { id: "f-points", name: "Points", data_type: "number", options: [] } as unknown as ProjectField;
const fields = [status, team, points];

const item = (id: string, over: Partial<ProjectItem> = {}): ProjectItem =>
  ({ id, content_type: "DraftIssue", draft: { title: id, body: "" }, fields: [], archived: false, ...over }) as ProjectItem;
const issue = (id: string, assignees: string[]) =>
  item(id, {
    content_type: "Issue",
    content: { assignees: assignees.map((login) => ({ login, avatar_url: "" })), labels: [], issue_field_values: [] },
  } as unknown as Partial<ProjectItem>);
const pointed = (id: string, n?: number) => item(id, { fields: n === undefined ? [] : [{ field_id: "f-points", name: "Points", data_type: "number", value: n }] } as Partial<ProjectItem>);

test("groupingOf: a select field's lanes are the API's, anything else's the cards'", () => {
  const g = groupingOf("f-team", fields, [], "f-status");
  assert.equal(g?.kind, "field");
  assert.deepEqual(
    g?.kind === "field" && g.rows.map((r) => r.name),
    ["No Team", "Web", "API"],
  );
  assert.equal(groupingOf("assignees", fields, [], "f-status")?.kind, "local");
  assert.equal(groupingOf("f-points", fields, [], "f-status")?.kind, "local");
  // None: nothing named, the title, the board's own columns, a deleted field.
  assert.equal(groupingOf("", fields, []), undefined);
  assert.equal(groupingOf("title", fields, []), undefined);
  assert.equal(groupingOf("f-status", fields, [], "f-status"), undefined);
  assert.equal(groupingOf("f-gone", fields, []), undefined);
});

test("laneRefusal: the project's fields move between lanes, the issue's don't", () => {
  assert.equal(laneRefusal(undefined), "");
  assert.equal(laneRefusal(groupingOf("f-team", fields, [])), "");
  assert.equal(laneRefusal(groupingOf("f-points", fields, [])), "");
  assert.match(laneRefusal(groupingOf("assignees", fields, [])), /Assignees belongs to the issue/);
  assert.match(laneRefusal(groupingOf("milestone", fields, [])), /Milestone/);
});

test("localRows: in the values' order, numbers as numbers, none last and always", () => {
  assert.deepEqual(
    localRows(["10", "2", "", "2", "bob"], "Points").map((r) => [r.key, r.name, r.value]),
    [
      ["v:2", "2", "2"],
      ["v:10", "10", "10"],
      ["v:bob", "bob", "bob"],
      ["none", "No Points", null],
    ],
  );
  assert.deepEqual(
    localRows([], "Assignees").map((r) => r.name),
    ["No Assignees"],
  );
});

test("localRowOf: the lane an item's value reads as", () => {
  const g = groupingOf("assignees", fields, [])!;
  assert.equal(g.kind, "local");
  if (g.kind !== "local") return;
  const rows = localRows(["alice", "bob"], g.name);
  assert.equal(localRowOf(rows, issue("a", ["bob"]), g.column), 1);
  assert.equal(localRowOf(rows, issue("b", []), g.column), 2);
  // A value no lane has yet: the none lane, not an error.
  assert.equal(localRowOf(rows, issue("c", ["carol"]), g.column), 2);
});

test("cellSpec: the column's value, asked for with both terms", () => {
  const [, web] = lanesOf(team);
  const [none, todo] = lanesOf(status);
  const c = cellSpec(web!, todo!);
  assert.equal(c.q, "f-team:o-web f-status:o-todo");
  assert.equal(c.value, "o-todo");
  assert.equal(c.name, "Todo in Web");
  assert.equal(c.key, "o-web|o-todo");
  assert.equal(cellSpec(web!, none!).q, "f-team:o-web no:f-status");
  assert.equal(cellSpecs(lanesOf(team), lanesOf(status)).length, 9);
});

test("cellAt and cellIndex: lane by lane", () => {
  assert.deepEqual(cellAt(0, 3), { row: 0, col: 0 });
  assert.deepEqual(cellAt(5, 3), { row: 1, col: 2 });
  assert.equal(cellIndex(1, 2, 3), 5);
  assert.deepEqual(cellAt(4, 0), { row: 4, col: 0 });
});

test("gridStep: across a lane's columns, up and down into the next open lane", () => {
  // Two lanes of three columns: cells 0-2 then 3-5.
  const sizes = [2, 0, 1, 3, 1, 0];
  const open = () => true;
  assert.deepEqual(gridStep({ lane: 0, index: 1 }, "ArrowRight", sizes, 3, open), { lane: 1, index: 0 });
  assert.deepEqual(gridStep({ lane: 2, index: 0 }, "ArrowRight", sizes, 3, open), { lane: 2, index: 0 });
  assert.deepEqual(gridStep({ lane: 3, index: 0 }, "ArrowLeft", sizes, 3, open), { lane: 3, index: 0 });
  assert.deepEqual(gridStep({ lane: 4, index: 1 }, "ArrowLeft", sizes, 3, open), { lane: 3, index: 1 });
  // Down from a cell's end goes to the same column of the lane below, at its top.
  assert.deepEqual(gridStep({ lane: 0, index: 1 }, "ArrowDown", sizes, 3, open), { lane: 0, index: 2 });
  assert.deepEqual(gridStep({ lane: 0, index: 2 }, "ArrowDown", sizes, 3, open), { lane: 3, index: 0 });
  assert.deepEqual(gridStep({ lane: 3, index: 3 }, "ArrowDown", sizes, 3, open), { lane: 3, index: 3 });
  // Up from a cell's top goes to the lane above, at its end.
  assert.deepEqual(gridStep({ lane: 4, index: 0 }, "ArrowUp", sizes, 3, open), { lane: 1, index: 0 });
  assert.deepEqual(gridStep({ lane: 3, index: 0 }, "ArrowUp", sizes, 3, open), { lane: 0, index: 2 });
  assert.deepEqual(gridStep({ lane: 0, index: 0 }, "ArrowUp", sizes, 3, open), { lane: 0, index: 0 });
  // A folded lane is passed over.
  const three = [1, 1, 1];
  assert.deepEqual(gridStep({ lane: 0, index: 1 }, "ArrowDown", three, 1, (r) => r !== 1), { lane: 2, index: 0 });
  assert.deepEqual(gridStep({ lane: 2, index: 0 }, "ArrowUp", three, 1, (r) => r !== 1), { lane: 0, index: 1 });
  assert.deepEqual(gridStep({ lane: 0, index: 1 }, "ArrowDown", three, 1, (r) => r === 0), { lane: 0, index: 1 });
  assert.deepEqual(gridStep({ lane: 3, index: 1 }, "Home", sizes, 3, open), { lane: 3, index: 0 });
  assert.deepEqual(gridStep({ lane: 3, index: 1 }, "End", sizes, 3, open), { lane: 3, index: 3 });
});

test("laneSet and withLane: a move to another lane is one write of both fields", () => {
  const byTeam = groupingOf("f-team", fields, [], "f-status");
  const [, todo, done] = lanesOf(status);
  const [noTeam, web] = lanesOf(team);
  const body = moveWrite({ view: 1, field: status, from: todo!, to: done!, after: "x", reorder: true });
  assert.deepEqual(withLane(body, laneSet(byTeam, web!)), {
    fields: [
      { field: "f-status", value: "o-done" },
      { field: "f-team", value: "o-web" },
    ],
    move: { view: 1, after: "x" },
  });
  // Only the lane changes: its field alone, and the order.
  const same = moveWrite({ view: 1, field: status, from: todo!, to: todo!, after: null, reorder: false });
  assert.deepEqual(withLane(same, laneSet(byTeam, noTeam!)), { fields: [{ field: "f-team", value: null }] });
  // A lane of a number: the number, and none clears it.
  const byPoints = groupingOf("f-points", fields, [], "f-status");
  const rows = localRows(["3"], "Points");
  assert.deepEqual(laneSet(byPoints, rows[0]!), { field: "f-points", value: 3 });
  assert.deepEqual(laneSet(byPoints, rows[1]!), { field: "f-points", value: null });
  // The issue's own: nothing to set.
  assert.equal(laneSet(groupingOf("assignees", fields, []), rows[0]!), undefined);
  assert.equal(withLane(null, undefined), null);
});

test("relabelled: a card of local lanes reads as its new lane's before the API answers", () => {
  const byPoints = groupingOf("f-points", fields, [], "f-status");
  const rows = localRows(["3", "5"], "Points");
  const it = pointed("a", 3);
  const moved = relabelled(it, byPoints, rows[1]!);
  assert.equal(moved.fields.find((f) => f.field_id === "f-points")?.value, 5);
  assert.equal(it.fields[0]?.value, 3, "the card given isn't changed");
  assert.equal(relabelled(it, byPoints, rows[2]!).fields.length, 0);
  // Lanes the API lists: the card is moved between their lists instead.
  assert.equal(relabelled(it, groupingOf("f-team", fields, []), lanesOf(team)[1]!), it);
});

test("columnIndex: after the cell's card above, before its first, or at the column's end", () => {
  const col = [item("a"), item("b"), item("c"), item("d")];
  // The cell holds b and d (the others are other lanes').
  const cell = [col[1]!, col[3]!];
  assert.equal(columnIndex(col, cell, 0), 1);
  assert.equal(columnIndex(col, cell, 1), 2);
  assert.equal(columnIndex(col, cell, 2), 4);
  assert.equal(columnIndex(col, [], 0), 4);
});

test("clearsAsAbsent: a value that clears is left out, as the API's check takes it", () => {
  assert.deepEqual(clearsAsAbsent({ fields: [{ field: "f-team", value: null }, { field: "f-status", value: "o-done" }], move: { view: 1 } }), {
    fields: [{ field: "f-team" }, { field: "f-status", value: "o-done" }],
    move: { view: 1 },
  });
  const body = { fields: [{ field: "f-status", value: "o-done" }] };
  assert.equal(clearsAsAbsent(body), body);
  assert.deepEqual(clearsAsAbsent({ title: "x" }), { title: "x" });
});
