import { test } from "node:test";
import assert from "node:assert/strict";
import { matching, type SavedReply } from "./savedReplies.ts";

const r = (title: string, body: string): SavedReply => ({ id: title, title, body, created_at: "", updated_at: "" });

test("matching finds every word in the title or the text", () => {
  const all = [r("Thanks", "Thanks, merged!"), r("Duplicate", "Closing as a duplicate of #")];
  assert.deepEqual(matching(all, "").map((x) => x.title), ["Thanks", "Duplicate"]);
  assert.deepEqual(matching(all, "dup closing").map((x) => x.title), ["Duplicate"]);
  assert.deepEqual(matching(all, "MERGED").map((x) => x.title), ["Thanks"]);
  assert.deepEqual(matching(all, "nothing"), []);
});
