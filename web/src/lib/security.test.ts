import assert from "node:assert/strict";
import { test } from "node:test";
import { activity, alone, cities, countOf, describeSignal, evidenceLines, mapPoint, placeDetail, places, placesByCredential, sparkPath } from "./security.ts";

const sighting = (credential: string, network: string, asn: number, last: string, extra: Record<string, unknown> = {}) => ({
  credential_id: credential,
  actor: "bob",
  network,
  asn,
  asn_name: asn ? `Net ${asn}` : "",
  network_tags: [],
  ua_family: "git/2",
  first_seen: "2026-12-01T00:00:00Z",
  last_seen: last,
  seen: 2,
  last_ip: "",
  country: "",
  city: "",
  ...extra,
});

test("places group by provider, newest first", () => {
  const ps = places([
    sighting("a", "192.0.2.0/24", 64500, "2026-12-20T00:00:00Z"),
    sighting("b", "192.0.3.0/24", 64500, "2026-12-22T00:00:00Z", { network_tags: ["hosting"] }),
    sighting("a", "198.51.100.0/24", 0, "2026-12-24T00:00:00Z"),
  ]);
  assert.deepEqual(
    ps.map((p) => [p.name, p.networks.length, p.credentials.join(","), p.seen, p.tags.join(",")]),
    [
      ["198.51.100.0/24", 1, "a", 2, ""],
      ["Net 64500", 2, "a,b", 4, "hosting"],
    ],
  );
  assert.equal(ps[1].lastSeen, "2026-12-22T00:00:00Z");
});

test("with cities, places are cities, with their provider second", () => {
  const ps = places([
    sighting("a", "91.64.12.0/24", 3320, "2026-12-24T00:00:00Z", { city: "Berlin", country: "DE" }),
    sighting("b", "91.64.13.0/24", 3320, "2026-12-23T00:00:00Z", { city: "Berlin", country: "DE" }),
    sighting("a", "85.243.7.0/24", 3243, "2026-12-22T00:00:00Z", { city: "Lisbon", country: "PT", asn_name: "" }),
    // Another provider in the same city is another place.
    sighting("b", "3.208.44.0/24", 14618, "2026-12-21T00:00:00Z", { city: "Berlin", country: "DE" }),
    // No city: the provider, with its country.
    sighting("a", "192.0.2.0/24", 64500, "2026-12-20T00:00:00Z", { country: "US" }),
  ]);
  assert.deepEqual(
    ps.map((p) => [p.name, placeDetail(p), p.network, p.credentials.join(",")]),
    [
      ["Berlin, Germany", "Net 3320 · 2 networks", "AS3320", "a,b"],
      ["Lisbon, Portugal", "AS3243 · 85.243.7.0/24", "AS3243", "a"],
      ["Berlin, Germany", "Net 14618 · 3.208.44.0/24", "AS14618", "b"],
      ["Net 64500", "192.0.2.0/24 · United States", "AS64500", "a"],
    ],
  );
  const s = [sighting("a", "91.64.12.0/24", 3320, "2026-12-24T00:00:00Z", { city: "Berlin", country: "DE" }), sighting("a", "192.0.2.0/24", 0, "2026-12-24T00:00:00Z")];
  assert.deepEqual([...placesByCredential(s)], [["a", ["Berlin", "192.0.2.0/24"]]]);
});

test("a credential alone in a place", () => {
  const s = [
    sighting("a", "192.0.2.0/24", 64500, "2026-12-20T00:00:00Z"),
    sighting("b", "192.0.2.0/24", 64500, "2026-12-20T00:00:00Z"),
    sighting("b", "203.0.113.0/24", 64501, "2026-12-21T00:00:00Z"),
  ];
  assert.deepEqual([...alone(s)], [["b", ["AS64501"]]]);
  // One credential has nothing to be compared with.
  assert.equal(alone([s[2]]).size, 0);
});

test("a sparkline", () => {
  assert.equal(sparkPath([0, 2, 1], 10, 10), "M0 9 L5 1 L10 5");
  assert.equal(sparkPath([0, 0], 4, 4), "M0 3 L4 3");
  assert.equal(sparkPath([], 4, 4), "");
});

const signal = (id: number, cls: string, at: string, extra: Record<string, unknown> = {}) => ({
  id,
  at,
  class: cls,
  outcome: "allowed" as const,
  actor: "bob",
  actor_kind: "user",
  on_behalf_of: "",
  org: "acme",
  repo: "acme/widgets",
  source_ip: "",
  user_agent: "git/2.47",
  country: "",
  city: "",
  credential_id: "c1",
  detail: { kind: "fetch" } as Record<string, unknown>,
  ...extra,
});

test("runs of like signals are one", () => {
  const a = activity([
    signal(4, "git.access", "2026-12-24T10:03:00Z"),
    signal(3, "git.access", "2026-12-24T10:02:00Z"),
    signal(2, "git.access", "2026-12-24T10:01:00Z"),
    signal(1, "git.access", "2026-12-24T10:00:00Z", { detail: { kind: "clone" } }),
  ]);
  assert.deepEqual(
    a.map((x) => [x.first.id, x.count, x.since]),
    [
      [4, 3, "2026-12-24T10:01:00Z"],
      [1, 1, "2026-12-24T10:00:00Z"],
    ],
  );
});

test("signals in words", () => {
  assert.equal(describeSignal(signal(1, "git.access", "")), "Fetched acme/widgets");
  assert.equal(describeSignal(signal(1, "api.refused", "", { outcome: "refused", detail: { code: "ip_not_allowed" } })), "Refused: outside the IP allowlist");
  assert.equal(
    describeSignal(signal(1, "credential.use", "", { detail: { credential_kind: "session", asn_name: "Deutsche Telekom" } })),
    "Signed in from Deutsche Telekom",
  );
  assert.equal(describeSignal(signal(1, "git.refused", "", { repo: "", detail: { path: "acme/secret", reason: "not_found" } })), "Refused git access to acme/secret: not found");
  assert.equal(describeSignal(signal(1, "auth.grant", "", { detail: { agent_id: "agent_1", workspace: "wrkspc_1" } })), "Granted a token to agent_1 of workspace wrkspc_1");
  assert.equal(
    describeSignal(signal(1, "auth.grant", "", { outcome: "refused", detail: { agent_id: "agent_9", reason: "pending" } })),
    "Refused a token to agent_9: waiting for an owner's approval",
  );
  // An SSH key's use is no token's; the push rules' signals say what they are.
  assert.equal(
    describeSignal(signal(1, "credential.use", "", { detail: { credential_kind: "ssh_key", network: "91.64.12.0/24" } })),
    "Used an SSH key from 91.64.12.0/24",
  );
  assert.equal(describeSignal(signal(1, "credential.use", "", { detail: { credential_kind: "token" } })), "Used a token");
  assert.equal(
    describeSignal(signal(1, "workflow.changed", "", { detail: { path: ".github/workflows/ci.yml", status: "modified" } })),
    "Changed .github/workflows/ci.yml in acme/widgets",
  );
  assert.equal(
    describeSignal(signal(1, "workflow.changed", "", { repo: "", detail: { path: ".github/workflows/x.yml", status: "added", repo: "acme/site" } })),
    "Added .github/workflows/x.yml in acme/site",
  );
  assert.equal(describeSignal(signal(1, "tag.moved", "", { detail: { ref: "refs/tags/v1.4.0" } })), "Moved tag v1.4.0 in acme/widgets");
  assert.equal(
    describeSignal(signal(1, "git.refused", "", { outcome: "refused", detail: { reason: "leaked_token", kind: "push", path: "deploy.sh" } })),
    "Refused a push to acme/widgets: a live token in a pushed file",
  );
});

test("counts", () => {
  const cs = [
    { class: "git.access", outcome: "allowed" as const, count: 5 },
    { class: "api.refused", outcome: "refused" as const, count: 2 },
    { class: "git.refused", outcome: "refused" as const, count: 1 },
  ];
  assert.equal(countOf(cs, "git.access"), 5);
  assert.equal(countOf(cs, ["api.refused", "git.refused"], "refused"), 3);
});

test("cities group located sightings, newest first", () => {
  const ams = { city: "Amsterdam", country: "NL", location: { lat: 52.4, lon: 4.9 } };
  const cs = cities([
    sighting("t1", "192.0.2.0/24", 1, "2026-12-20T00:00:00Z", ams),
    sighting("t2", "198.51.100.0/24", 2, "2026-12-24T00:00:00Z", ams),
    sighting("t1", "203.0.113.0/24", 3, "2026-12-22T00:00:00Z", { city: "Singapore", country: "SG", location: { lat: 1.3, lon: 103.8 } }),
    sighting("t1", "10.0.0.0/24", 4, "2026-12-25T00:00:00Z"),
  ]);
  assert.deepEqual(
    cs.map((c) => [c.name, c.seen, c.credentials.length, c.lastSeen]),
    [
      ["Amsterdam", 4, 2, "2026-12-24T00:00:00Z"],
      ["Singapore", 2, 1, "2026-12-22T00:00:00Z"],
    ],
  );
  assert.deepEqual(mapPoint({ lat: 52.4, lon: 4.9 }), { x: 184.9, y: 37.6 });
});

test("evidence in words", () => {
  assert.deepEqual(
    evidenceLines({ window: "10m0s", count: 31, refs: ["refs/tags/v1.0", "refs/tags/v1.1"], refs_total: 24, withheld: false }),
    ["window: 10m0s", "count: 31", "tags: v1.0, v1.1 and 22 more"],
  );
  assert.deepEqual(evidenceLines({ refs: ["refs/tags/v2"], refs_total: 1 }), ["tags: v2"]);
  assert.deepEqual(evidenceLines({ field: "asn", value: "AS3320", baseline: "AS3320", values: ["a", "b"] }), ["field: asn", "value: AS3320", "values: a, b"]);
});
