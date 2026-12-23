import { test } from "node:test";
import assert from "node:assert/strict";
import { contains, validCIDR } from "./cidr.ts";

test("valid networks and addresses", () => {
  for (const c of ["203.0.113.0/24", "10.0.0.0/8", "127.0.0.1", "0.0.0.0/0", "2001:db8::/32", "::1", "fe80::1/64", "1:2:3:4:5:6:7:8"]) assert.ok(validCIDR(c), c);
  for (const c of ["", "office", "10.0.0.0/33", "256.0.0.1", "10.0.0", "2001:db8::/129", "1::2::3", "10.0.0.0/8/8", "1:2:3:4:5:6:7:8:9"]) assert.ok(!validCIDR(c), c);
});

test("contains", () => {
  assert.ok(contains("127.0.0.0/8", "127.0.0.1"));
  assert.ok(contains("203.0.113.7", "203.0.113.7"));
  assert.ok(!contains("10.0.0.0/8", "127.0.0.1"));
  assert.ok(contains("0.0.0.0/0", "198.51.100.1"));
  assert.ok(contains("2001:db8::/32", "2001:db8:1::5"));
  assert.ok(!contains("2001:db8::/32", "127.0.0.1"));
  assert.ok(!contains("10.0.0.0/8", "::1"));
});
