import assert from "node:assert/strict";
import { test } from "node:test";
import { batches, changes, fromCSV, rows, toCSV } from "./people.ts";

const id = "0b0e4a52-6c1c-4f3b-9a51-0d6a3f1f2a11";
const zoe = { id, host: "https://github.com", source_id: "501", login: "zoe", wrote: 3 };

test("a CSV comes back as it went, with whom each is", () => {
  const text = toCSV([{ ...zoe, person: { login: "bob", kind: "user" } }, zoe]);
  assert.equal(text.split("\r\n")[0], "id,host,source_id,login,wrote,person");
  assert.deepEqual(fromCSV(text), [
    { id, person: "bob" },
    { id, person: "" },
  ]);
});

test("a cell can't be a formula", () => {
  assert.match(toCSV([{ ...zoe, login: '=HYPERLINK("x")' }]), /,"'=HYPERLINK\(""x""\)",/);
});

test("what spreadsheets write", () => {
  assert.deepEqual(rows('\uFEFFa;b\r\n"x;1";"say ""hi"""\r\n;\r\n'), [
    ["a", "b"],
    ["x;1", 'say "hi"'],
  ]);
  assert.deepEqual(fromCSV(`Person,ID\n bob@acme.test ,${id.toUpperCase()}`), [{ id, person: "bob@acme.test" }]);
});

test("a CSV that can't be read says why", () => {
  assert.throws(() => fromCSV("login,person\nzoe,bob\n"), /columns id and person/);
  assert.throws(() => fromCSV(`id,person\n${id},bob\nzoe,bob\n`), /Row 3 has no id/);
  assert.throws(() => fromCSV(""), /columns/);
});

test("only what changes is shown, and it is sent in parts", () => {
  const m = { id, host: "", source_id: "", login: "zoe", confidential_issues: 0, problem: "" };
  const bob = { login: "bob", kind: "user" } as const;
  assert.equal(changes({ ...m, was: bob, person: bob }), false);
  assert.equal(changes({ ...m, was: bob }), true);
  assert.equal(changes({ ...m, problem: "no" }), true);
  assert.deepEqual(batches([1, 2, 3], 2), [[1, 2], [3]]);
});
