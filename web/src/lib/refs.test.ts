import assert from "node:assert/strict";
import { test } from "node:test";
import type { TimelineItem } from "@/api/types";
import { referrer, shortRef, splitName } from "./refs.ts";

const at = "2026-12-23T00:00:00Z";

test("referrer: what refers to this, or nothing", () => {
  const data = { repository: "acme/site", number: 4, title: "T", state: "closed", pull_request: true, merged: true, comment_id: "c1" };
  assert.deepEqual(referrer({ id: "x", kind: "referenced", at, data } as TimelineItem), {
    repo: { owner: "acme", repo: "site" }, number: 4, title: "T", state: "closed", pull: true, merged: true, hash: "#comment-c1",
  });
  const hash = (d: object) => referrer({ id: "x", kind: "referenced", at, data: { repository: "acme/site", number: 4, ...d } } as TimelineItem)?.hash;
  assert.deepEqual([hash({}), hash({ review_id: "r1" }), hash({ review_comment_id: "l1" })], ["", "#review-r1", "#rc-l1"]);
  assert.equal(referrer({ id: "x", kind: "referenced", at } as TimelineItem), undefined);
});

test("shortRef: the repo only when it's another", () => {
  const here = splitName("acme/widgets");
  assert.equal(shortRef(here, splitName("Acme/widgets"), 1), "#1");
  assert.equal(shortRef(here, splitName("acme/site"), 1), "acme/site#1");
});
