import { test } from "node:test";
import assert from "node:assert/strict";
import { groupThreads } from "./reviews.ts";
import type { PullReviewComment } from "@/api/types";

const c = (id: string, in_reply_to?: string) => ({ id, ...(in_reply_to ? { in_reply_to } : {}) }) as PullReviewComment;

test("threads: roots first, replies in order, a reply before its root still grouped", () => {
  const got = groupThreads([c("r2", "a"), c("a"), c("b"), c("r1", "a"), c("r3", "b")]).map((t) => t.map((x) => x.id));
  assert.deepEqual(got, [["a", "r2", "r1"], ["b", "r3"]]);
});
