import { test } from "node:test";
import assert from "node:assert/strict";
import { parseTable, separatorOf } from "./csv.ts";

test("separatorOf", () => {
  assert.equal(separatorOf("data/a.CSV"), ",");
  assert.equal(separatorOf("a.tsv"), "\t");
  assert.equal(separatorOf("a.csv.txt"), undefined);
});

test("plain rows, with and without a final line break", () => {
  assert.deepEqual(parseTable("a,b\n1,2\n", ",").rows, [["a", "b"], ["1", "2"]]);
  assert.deepEqual(parseTable("a,b\r\n1,2", ",").rows, [["a", "b"], ["1", "2"]]);
  assert.deepEqual(parseTable("", ",").rows, []);
});

test("quoted fields hold separators, quotes and line breaks", () => {
  const t = parseTable('name,note\n"Smith, J","said ""hi""\nthen left"\n', ",");
  assert.deepEqual(t.rows, [["name", "note"], ["Smith, J", 'said "hi"\nthen left']]);
  assert.equal(t.unclosed, false);
});

test("lenient: ragged rows, empty fields, a quote mid-field, a BOM", () => {
  const t = parseTable('\ufeffa,b,c\n1\n2,,x"y\n', ",");
  assert.deepEqual(t.rows, [["a", "b", "c"], ["1"], ["2", "", 'x"y']]);
  assert.equal(t.width, 3);
});

test("an unclosed quote is reported", () => {
  assert.equal(parseTable('a,"b\n1,2\n', ",").unclosed, true);
});

test("tabs, and a row limit", () => {
  const t = parseTable("a\tb\n1\t2\n3\t4\n", "\t", 2);
  assert.deepEqual(t.rows, [["a", "b"], ["1", "2"]]);
  assert.equal(t.more, true);
  assert.equal(parseTable("a\tb\n1\t2\n", "\t", 2).more, false);
});
