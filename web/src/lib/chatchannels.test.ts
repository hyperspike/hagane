import { test } from "node:test";
import assert from "node:assert/strict";
import { channelSlug, conversationTitle, totalUnread, validChannel } from "./chatchannels.ts";

test("channelSlug makes a name the API takes", () => {
  assert.equal(channelSlug("  Release Plans! "), "release-plans");
  assert.equal(channelSlug("--x_y"), "x_y");
  assert.equal(channelSlug("a".repeat(90)).length, 80);
  assert.ok(validChannel(channelSlug("Team Chat 2")));
  assert.ok(!validChannel("Bad Name"));
  assert.ok(!validChannel(""));
});

test("conversationTitle names each kind", () => {
  assert.equal(conversationTitle({ kind: "channel", name: "general", org: "acme" }), "acme #general");
  assert.equal(conversationTitle({ kind: "channel", name: "infra", org: "acme", team: "platform" }), "acme/platform #infra");
  assert.equal(conversationTitle({ kind: "thread", name: "", repository: "acme/widgets", issue_number: 4 }), "acme/widgets#4");
  assert.equal(conversationTitle({ kind: "task", name: "", repository: "acme/widgets", agent_task_number: 7 }), "acme/widgets task 7");
});

test("totalUnread adds up the list", () => {
  assert.equal(totalUnread([{ unread: 2 }, { unread: 0 }, { unread: 3 }]), 5);
  assert.equal(totalUnread([]), 0);
});

test("conversationTitle names a direct conversation by the others in it", () => {
  const who = (login: string) => ({ login, kind: "user" as const });
  assert.equal(conversationTitle({ kind: "direct", name: "", people: [who("bob"), who("dave"), who("erin")] }, "bob"), "dave, erin");
  assert.equal(conversationTitle({ kind: "direct", name: "", people: [who("bob")] }, "bob"), "bob");
  assert.equal(conversationTitle({ kind: "direct", name: "" }, "bob"), "Direct conversation");
});
