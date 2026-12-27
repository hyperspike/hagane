import assert from "node:assert/strict";
import { test } from "node:test";
import { bannerText, headerMode, refusesWrites } from "./maintenance.ts";

test("the header's mode", () => {
  assert.equal(headerMode(null), "off");
  assert.equal(headerMode("read-only"), "read-only");
  assert.equal(headerMode("draining"), "draining");
  assert.equal(headerMode("<script>"), "off");
});

test("the banner says why, and until when only while that's ahead", () => {
  const now = new Date("2026-12-27T12:00:00Z");
  assert.equal(bannerText({ mode: "off" }, now), "");
  const ro = bannerText({ mode: "read-only", source: "operator", reason: "Postgres upgrade", until: "2026-12-27T13:00:00Z" }, now);
  assert.match(ro, /^Hagane is in maintenance\. Postgres upgrade\. Changes are paused; reading, cloning and pulling go on\. Expected back by /);
  assert.doesNotMatch(bannerText({ mode: "read-only", until: "2026-12-27T11:00:00Z" }, now), /Expected back/);
  assert.match(bannerText({ mode: "draining" }, now), /^Hagane is about to go into maintenance\./);
  assert.match(bannerText({ mode: "read-only", source: "licence", reason: "The licence expired on 1 December." }, now), /^The licence expired on 1 December\. Changes/);
  assert.equal(refusesWrites({ mode: "draining" }), true);
  assert.equal(refusesWrites({ mode: "off" }), false);
});
