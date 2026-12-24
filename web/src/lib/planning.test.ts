import { test } from "node:test";
import assert from "node:assert/strict";
import type { IssueField, IssueType } from "@/api/types";
import { contrast, labelText } from "./labels.ts";
import { COLORS, fieldsFor, parsed, shown } from "./planning.ts";

const field = (id: string, type_ids: string[] = [], is_enabled = true) => ({ id, type_ids, is_enabled, data_type: "number" }) as unknown as IssueField;

test("fieldsFor: every type's, and the given type's, but no archived one", () => {
  const bug = { id: "b" } as IssueType;
  const fs = [field("all"), field("bugs", ["b"]), field("tasks", ["t"]), field("off", [], false)];
  assert.deepEqual(fieldsFor(fs, bug).map((f) => f.id), ["all", "bugs"]);
  assert.deepEqual(fieldsFor(fs, null).map((f) => f.id), ["all"]);
});

test("shown and parsed", () => {
  assert.equal(shown(undefined), "");
  assert.equal(shown({ value: 3 } as never), "3");
  assert.equal(shown({ value: "x", single_select_option: { name: "High" } } as never), "High");
  assert.equal(parsed(field("n"), " 2.5 "), 2.5);
  assert.equal(parsed(field("n"), ""), null);
});

test("every type colour reads as a chip", () => {
  for (const c of Object.values(COLORS)) assert.ok(contrast(c, labelText(c)) >= 4.5, c);
});
