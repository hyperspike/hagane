import { test } from "node:test";
import assert from "node:assert/strict";
import type { ProjectField, ProjectItem, ProjectView } from "@/api/types";
import {
  addDays,
  afterFor,
  breaks,
  canReorder,
  cellText,
  columnsOf,
  countFor,
  dayNumber,
  dragged,
  groupBy,
  indexAt,
  inputValue,
  iterationAt,
  iterationDates,
  iterationLast,
  iterationState,
  issueEditable,
  laneQuery,
  loginsToAdd,
  milestoneOf,
  lanesOf,
  moveWrite,
  nextIteration,
  placed,
  roadmapRange,
  roadmapSource,
  spanOf,
  step,
  termValue,
  terms,
  withBreak,
  withoutBreak,
  withTerm,
} from "./projects.ts";

const status = {
  id: "f-status",
  name: "Status",
  data_type: "single_select",
  options: [
    { id: "o-todo", name: "Todo", color: "green", description: "" },
    { id: "o-doing", name: "In progress", color: "yellow", description: "" },
  ],
} as unknown as ProjectField;
const sprint = {
  id: "f-sprint",
  name: "Sprint",
  data_type: "iteration",
  options: [],
  configuration: {
    duration: 14,
    start_date: "2026-12-01",
    iterations: [{ id: "i-2", title: "Iteration 2", start_date: "2026-12-15", duration: 14 }],
    completed_iterations: [{ id: "i-1", title: "Iteration 1", start_date: "2026-12-01", duration: 14 }],
  },
} as unknown as ProjectField;
const start = { id: "f-start", name: "Start", data_type: "date", options: [] } as unknown as ProjectField;
const end = { id: "f-end", name: "End", data_type: "date", options: [] } as unknown as ProjectField;

const item = (id: string, over: Partial<ProjectItem> = {}): ProjectItem =>
  ({ id, content_type: "DraftIssue", draft: { title: id, body: "" }, fields: [], archived: false, ...over }) as ProjectItem;

test("afterFor: after the card above where it lands, or first", () => {
  const lane = ["a", "b", "c"];
  assert.equal(afterFor(lane, "x", 0), null);
  assert.equal(afterFor(lane, "x", 1), "a");
  assert.equal(afterFor(lane, "x", 3), "c");
  assert.equal(afterFor(lane, "x", 9), "c");
  // Moving within its own lane: it isn't counted.
  assert.equal(afterFor(lane, "a", 1), "b");
  assert.equal(afterFor(lane, "c", 0), null);
  assert.equal(afterFor(lane, "b", 2), "c");
  assert.equal(afterFor([], "x", 0), null);
});

test("placed: in at the index, out of where it was", () => {
  const [a, b, c] = [item("a"), item("b"), item("c")];
  assert.deepEqual(placed([a, b, c], a, 2).map((x) => x.id), ["b", "c", "a"]);
  assert.deepEqual(placed([a, b], c, 1).map((x) => x.id), ["a", "c", "b"]);
  assert.deepEqual(placed([a, b], c, -4).map((x) => x.id), ["c", "a", "b"]);
});

test("step: a board moves across lanes, a table runs through them", () => {
  const sizes = [2, 0, 3];
  assert.deepEqual(step({ lane: 0, index: 2 }, "ArrowRight", sizes, "horizontal"), { lane: 1, index: 0 });
  assert.deepEqual(step({ lane: 2, index: 3 }, "ArrowRight", sizes, "horizontal"), { lane: 2, index: 3 });
  assert.deepEqual(step({ lane: 1, index: 0 }, "ArrowLeft", sizes, "horizontal"), { lane: 0, index: 0 });
  assert.deepEqual(step({ lane: 0, index: 0 }, "ArrowUp", sizes, "horizontal"), { lane: 0, index: 0 });
  assert.deepEqual(step({ lane: 0, index: 2 }, "ArrowDown", sizes, "horizontal"), { lane: 0, index: 2 });
  assert.deepEqual(step({ lane: 0, index: 2 }, "ArrowDown", sizes, "vertical"), { lane: 1, index: 0 });
  assert.deepEqual(step({ lane: 2, index: 0 }, "ArrowUp", sizes, "vertical"), { lane: 1, index: 0 });
  assert.deepEqual(step({ lane: 0, index: 1 }, "ArrowLeft", sizes, "vertical"), { lane: 0, index: 1 });
  assert.deepEqual(step({ lane: 2, index: 1 }, "End", sizes, "horizontal"), { lane: 2, index: 3 });
  assert.deepEqual(step({ lane: 2, index: 1 }, "Home", sizes, "horizontal"), { lane: 2, index: 0 });
});

test("indexAt: below the middles passed", () => {
  assert.equal(indexAt(5, [10, 30, 50]), 0);
  assert.equal(indexAt(31, [10, 30, 50]), 2);
  assert.equal(indexAt(99, [10, 30, 50]), 3);
});

test("canReorder: not sorted, not with a filter of its own", () => {
  assert.equal(canReorder({ sort_by: "" } as ProjectView, false), true);
  assert.equal(canReorder({ sort_by: "title" } as ProjectView, false), false);
  assert.equal(canReorder({} as ProjectView, true), false);
  assert.equal(canReorder(undefined, false), false);
});

test("lanesOf: No <field> first, then options or the iterations to come", () => {
  const ls = lanesOf(status);
  assert.deepEqual(ls.map((l) => l.name), ["No Status", "Todo", "In progress"]);
  assert.equal(ls[0]!.q, "no:f-status");
  assert.equal(ls[0]!.value, null);
  assert.equal(ls[2]!.q, "f-status:o-doing");
  assert.equal(ls[2]!.value, "o-doing");
  const its = lanesOf(sprint);
  assert.deepEqual(its.map((l) => l.key), ["none", "i-2"]);
  assert.equal(its[1]!.dates, "Dec 15 – Dec 28");
  assert.equal(laneQuery(" is:open ", "", "f-status:o-todo"), "is:open f-status:o-todo");
});

test("columnsOf: the title first; an empty view shows the fields", () => {
  assert.deepEqual(columnsOf([], [status], []).map((c) => c.key), ["title", "assignees", "f-status"]);
  const cs = columnsOf(["labels", "f-status", "gone", "issue_field:x"], [status], [{ id: "x", name: "Priority", data_type: "single_select" }]);
  assert.deepEqual(cs.map((c) => [c.key, c.kind, c.name]), [
    ["title", "builtin", "Title"],
    ["labels", "builtin", "Labels"],
    ["f-status", "field", "Status"],
    ["gone", "unknown", "Deleted field"],
    ["issue_field:x", "issue_field", "Priority"],
  ]);
});

test("cellText and groupBy", () => {
  const withStatus = (id: string, o?: string) =>
    item(id, { fields: o ? [{ field_id: "f-status", name: "Status", data_type: "single_select", value: o, single_select_option: { id: o, name: o, color: "gray", description: "" } }] : [] });
  const [c] = columnsOf(["f-status"], [status], []).filter((x) => x.key === "f-status");
  const items = [withStatus("a", "Todo"), withStatus("b"), withStatus("c", "Done"), withStatus("d", "Todo")];
  assert.equal(cellText(items[0]!, c!), "Todo");
  assert.deepEqual(
    groupBy(items, c!).map((g) => [g.name, g.items.map((x) => x.id)]),
    [
      ["Todo", ["a", "d"]],
      ["Done", ["c"]],
      ["", ["b"]],
    ],
  );
});

test("inputValue: blank clears, numbers are numbers", () => {
  assert.equal(inputValue("number", " 3.5 "), 3.5);
  assert.equal(inputValue("number", "x"), "x");
  assert.equal(inputValue("text", "  "), null);
  assert.equal(inputValue("date", "2026-12-24"), "2026-12-24");
});

test("filters: split outside quotes, a term replaced or dropped", () => {
  assert.deepEqual(terms('status:"In progress" -label:bug  words'), ['status:"In progress"', "-label:bug", "words"]);
  assert.equal(withTerm("is:open status:Todo", "status", "In progress"), 'is:open status:"In progress"');
  assert.equal(withTerm("is:open status:Todo", "Status", ""), "is:open");
  assert.equal(withTerm("-status:Done", "status", "Todo"), "-status:Done status:Todo");
  assert.equal(withTerm("", "Start date", "2026-01-01"), '"Start date":2026-01-01');
  assert.equal(termValue('is:open status:"In progress"', "STATUS"), "In progress");
  assert.equal(termValue("-status:Done", "status"), "");
});

test("dates: in UTC days, so no time zone moves them", () => {
  assert.equal(addDays("2026-12-31", 1), "2027-01-01");
  assert.equal(addDays("2024-03-01", -1), "2024-02-29");
  assert.equal(dayNumber("1970-01-02"), 1);
  assert.equal(iterationLast({ start_date: "2026-12-01", duration: 14 }), "2026-12-14");
  assert.equal(iterationDates({ start_date: "2026-12-01", duration: 14 }), "Dec 1 – Dec 14");
});

test("iterationState: over, under way, to come", () => {
  const it = { start_date: "2026-12-01", duration: 14 };
  assert.equal(iterationState(it, "2026-11-30"), "upcoming");
  assert.equal(iterationState(it, "2026-12-01"), "current");
  assert.equal(iterationState(it, "2026-12-14"), "current");
  assert.equal(iterationState(it, "2026-12-15"), "completed");
});

test("iterations: the next follows the last; breaks are gaps", () => {
  const list = [
    { id: "a", title: "Iteration 1", start_date: "2026-12-01", duration: 14 },
    { id: "b", title: "Iteration 2", start_date: "2026-12-15", duration: 14 },
  ];
  assert.deepEqual(nextIteration(list, 7, "2026-01-01"), { title: "Iteration 3", start_date: "2026-12-29", duration: 7 });
  assert.deepEqual(nextIteration([], 14, "2026-01-05"), { title: "Iteration 1", start_date: "2026-01-05", duration: 14 });
  assert.deepEqual(breaks(list), []);
  const broken = withBreak(list, 1, 7);
  assert.equal(broken[1]!.start_date, "2026-12-22");
  assert.deepEqual(breaks(broken), [{ before: 1, days: 7 }]);
  assert.deepEqual(nextIteration(broken, 14, "").start_date, "2027-01-05");
  assert.deepEqual(withoutBreak(broken, 1), list);
  // Out of order in, in date order out.
  assert.deepEqual(breaks([broken[1]!, broken[0]!]), [{ before: 1, days: 7 }]);
});

test("roadmapSource: the view's date fields, else the project's, else an iteration", () => {
  const fields = [status, sprint, start, end];
  const src = roadmapSource(["f-end", "title"], fields, []);
  assert.equal(src.kind === "dates" && src.start.fieldId, "f-end");
  assert.equal(src.kind === "dates" && src.end, undefined);
  const both = roadmapSource([], fields, []);
  assert.deepEqual(both.kind === "dates" && [both.start.key, both.end?.key], ["f-start", "f-end"]);
  assert.equal(roadmapSource(["f-sprint"], fields, []).kind, "iteration");
  assert.equal(roadmapSource([], [status, sprint], []).kind, "iteration");
  const issue = roadmapSource([], [status], [{ id: "t", name: "Target date", data_type: "date" }]);
  assert.deepEqual(issue.kind === "dates" && [issue.start.key, issue.start.issue], ["issue_field:t", true]);
  assert.equal(roadmapSource([], [status], []).kind, "none");
});

test("spanOf: one date makes a day; ends never cross", () => {
  const src = roadmapSource([], [start, end], []);
  const v = (field_id: string, value: string) => ({ field_id, name: "", data_type: "date" as const, value });
  assert.equal(spanOf(item("a"), src), null);
  assert.deepEqual(spanOf(item("a", { fields: [v("f-start", "2026-12-01")] }), src), { start: "2026-12-01", end: "2026-12-01" });
  assert.deepEqual(spanOf(item("a", { fields: [v("f-start", "2026-12-05"), v("f-end", "2026-12-01")] }), src), { start: "2026-12-05", end: "2026-12-05" });
  const it = item("a", { fields: [{ field_id: "f-sprint", name: "Sprint", data_type: "iteration", value: "Iteration 2", iteration: { id: "i-2", title: "Iteration 2", start_date: "2026-12-15", duration: 14 } }] });
  assert.deepEqual(spanOf(it, roadmapSource(["f-sprint"], [sprint], [])), { start: "2026-12-15", end: "2026-12-28" });
});

test("dragged: moving keeps the length; an end stops at the other", () => {
  const s = { start: "2026-12-01", end: "2026-12-05" };
  assert.deepEqual(dragged(s, "move", 3), { start: "2026-12-04", end: "2026-12-08" });
  assert.deepEqual(dragged(s, "start", 10), { start: "2026-12-05", end: "2026-12-05" });
  assert.deepEqual(dragged(s, "end", -10), { start: "2026-12-01", end: "2026-12-01" });
  assert.deepEqual(dragged(s, "end", 2), { start: "2026-12-01", end: "2026-12-07" });
});

test("iterationAt: the one a day is in, else the next", () => {
  const its = [
    { id: "b", start_date: "2026-12-22", duration: 7 },
    { id: "a", start_date: "2026-12-01", duration: 14 },
  ];
  assert.equal(iterationAt(its, "2026-12-03")?.id, "a");
  assert.equal(iterationAt(its, "2026-12-16")?.id, "b");
  assert.equal(iterationAt(its, "2027-01-30"), undefined);
});

test("roadmapRange: from a Monday, around today and every span", () => {
  const r = roadmapRange([{ start: "2026-10-01", end: "2027-03-01" }], "2026-12-24");
  assert.equal((r.first + 3) % 7, 0);
  assert.ok(r.first <= dayNumber("2026-09-24"));
  assert.ok(r.first + r.days - 1 >= dayNumber("2027-03-08"));
});

test("moveWrite: the value when the lane changes, the place when the order may", () => {
  const [none, todo, doing] = lanesOf(status);
  assert.deepEqual(moveWrite({ view: 2, field: status, from: todo!, to: doing!, after: "x", reorder: true }), {
    fields: [{ field: "f-status", value: "o-doing" }],
    move: { view: 2, after: "x" },
  });
  assert.deepEqual(moveWrite({ view: 2, field: status, from: todo!, to: none!, after: null, reorder: false }), { fields: [{ field: "f-status", value: null }] });
  assert.deepEqual(moveWrite({ view: 2, field: status, from: todo!, to: todo!, after: null, reorder: true }), { move: { view: 2 } });
  assert.equal(moveWrite({ view: 2, field: status, from: todo!, to: todo!, after: "x", reorder: false }), null);
});

test("countFor: a lane's entry of counts_by, the one without an id for none", () => {
  const [none, todo, doing] = lanesOf(status);
  const counts = [{ id: "o-todo", name: "Todo", count: 3 }, { count: 2 }];
  assert.equal(countFor(counts, todo!), 3);
  assert.equal(countFor(counts, none!), 2);
  assert.equal(countFor(counts, doing!), 0);
});

test("cellText: parent, sub-issues, linked pull requests and reviewers", () => {
  const it = item("a", {
    content_type: "Issue",
    content: {
      parent: { id: "p", repository: "acme/w", number: 4, title: "Epic", state: "open", confidential: false },
      sub_issues_summary: { total: 5, completed: 2, percent_completed: 40 },
      linked_pull_requests: [{ repository: "acme/w", number: 9, title: "Fix", state: "open" }],
      reviewers: [{ login: "bob", kind: "user" }],
      issue_field_values: [],
    },
  } as unknown as Partial<ProjectItem>);
  const text = (k: string) => cellText(it, columnsOf([k], [], []).find((c) => c.key === k)!);
  assert.equal(text("parent_issue"), "acme/w#4 Epic");
  assert.equal(text("sub_issues_progress"), "2 of 5");
  assert.equal(text("linked_pull_requests"), "acme/w#9");
  assert.equal(text("reviewers"), "bob");
});

test("issueEditable: the issue's viewer_can, never the project's, and never a draft's", () => {
  const issue = (edit: boolean, triage: boolean) =>
    item("i", { content_type: "Issue", content: { title: "Bug", assignees: [], labels: [], viewer_can: { edit, triage } } } as unknown as Partial<ProjectItem>);
  const author = issue(true, false);
  assert.equal(issueEditable(author, "title"), true);
  for (const k of ["assignees", "labels", "milestone"]) assert.equal(issueEditable(author, k), false, k);
  const triager = issue(true, true);
  for (const k of ["title", "assignees", "labels", "milestone"]) assert.equal(issueEditable(triager, k), true, k);
  // Not the issue's to edit here: its repository, its type, a field.
  for (const k of ["repository", "type", "reviewers", "f-status"]) assert.equal(issueEditable(triager, k), false, k);
  const reader = issue(false, false);
  for (const k of ["title", "assignees", "labels", "milestone"]) assert.equal(issueEditable(reader, k), false, k);
  assert.equal(issueEditable(item("draft"), "title"), false);
});

test("loginsToAdd: split, without @, each once, not those assigned", () => {
  assert.deepEqual(loginsToAdd("alice, @bob  carol", []), ["alice", "bob", "carol"]);
  assert.deepEqual(loginsToAdd("Alice bob alice", [{ login: "bob" }]), ["Alice"]);
  assert.deepEqual(loginsToAdd(" , @ ", []), []);
});

test("milestoneOf: by its title, among the repo's open ones", () => {
  const list = [
    { id: "m1", title: "v1" },
    { id: "m2", title: "v2" },
  ];
  assert.equal(milestoneOf("v2", list)?.id, "m2");
  assert.equal(milestoneOf("v0", list), undefined);
  assert.equal(milestoneOf(undefined, list), undefined);
  assert.equal(milestoneOf("", list), undefined);
});
