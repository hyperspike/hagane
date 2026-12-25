import { test } from "node:test";
import assert from "node:assert/strict";
import type { components } from "../api/schema";
import { mergeMessage, parseLogins, sendsOn } from "./chatlist.ts";

type ChatMessage = components["schemas"]["ChatMessage"];
const msg = (id: string, pos: number, body = ""): ChatMessage =>
  ({ id, pos, body, conversation_id: "c", created_at: "", deleted: false, edits: 0, reactions: { counts: {}, viewer: [] }, viewer_can: { edit: false, delete: false } }) as ChatMessage;

test("mergeMessage adds in order of pos, and a newer copy replaces the old", () => {
  let l = mergeMessage([], msg("b", 2));
  l = mergeMessage(l, msg("a", 1));
  l = mergeMessage(l, msg("c", 3));
  assert.deepEqual(l.map((m) => m.id), ["a", "b", "c"]);
  l = mergeMessage(l, msg("b", 2, "edited"));
  assert.deepEqual(l.map((m) => m.body), ["", "edited", ""]);
});

test("sendsOn follows your setting; Ctrl+Enter always sends, Shift+Enter never", () => {
  const key = (k: Partial<{ key: string; shiftKey: boolean; ctrlKey: boolean; metaKey: boolean; isComposing: boolean }>) => ({ key: "Enter", shiftKey: false, ctrlKey: false, metaKey: false, ...k });
  assert.equal(sendsOn(key({}), true), true);
  assert.equal(sendsOn(key({}), false), false);
  assert.equal(sendsOn(key({ ctrlKey: true }), false), true);
  assert.equal(sendsOn(key({ shiftKey: true }), true), false);
  assert.equal(sendsOn(key({ isComposing: true }), true), false);
  assert.equal(sendsOn(key({ key: "a" }), true), false);
});

test("parseLogins splits on commas and spaces, drops @ and repeats", () => {
  assert.deepEqual(parseLogins(" @dave, erin  dave,,"), ["dave", "erin"]);
  assert.deepEqual(parseLogins(""), []);
});
