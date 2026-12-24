import assert from "node:assert/strict";
import { test } from "node:test";
import { evaluate, parseFindings, reservedNumbers } from "./check-proto-breaking.mjs";

const proto = `
// reserved 7; in a comment does not count
message Outer {
  string project_id = 12;
  reserved 2, 9 to 11;
  message Inner { reserved 5; }
}
message Plain { string a = 1; }
`;
const dropped = (n, m) => ({
  path: "a.proto",
  type: "FIELD_NO_DELETE",
  message: `Previously present field "${n}" with name "x" on message "${m}" was deleted.`,
});
const read = () => proto;

test("reserved numbers belong to the message that states them", () => {
  assert.deepEqual(reservedNumbers(proto, "Outer"), [[2, 2], [9, 11]]);
  assert.deepEqual(reservedNumbers(proto, "Inner"), [[5, 5]]);
  assert.deepEqual(reservedNumbers(proto, "Plain"), []);
  assert.equal(reservedNumbers(proto, "Missing"), null);
});

test("a listed drop with a reserved number passes", () => {
  const f = dropped(10, "Outer");
  assert.deepEqual(evaluate([f], [f], read).problems, []);
});

test("a listed drop whose number is not reserved fails", () => {
  const f = dropped(5, "Outer");
  assert.equal(evaluate([f], [f], read).problems.length, 1);
});

test("a finding that is not listed fails", () => {
  const listed = dropped(2, "Outer");
  assert.equal(evaluate([dropped(9, "Outer")], [listed], read).problems.length, 1);
});

test("a listed finding that is gone is stale, not a failure", () => {
  const listed = dropped(2, "Outer");
  const result = evaluate([], [listed], read);
  assert.deepEqual(result.problems, []);
  assert.equal(result.stale.length, 1);
});

test("buf output that is not JSON is an error", () => {
  assert.throws(() => parseFindings("not json\n"));
});

test("a finding of a run from the repository root names the same file", () => {
  const f = dropped(10, "Outer");
  const line = JSON.stringify({ ...f, path: `libs/proto/${f.path}` });
  assert.deepEqual(evaluate(parseFindings(line), [f], read), { problems: [], stale: [] });
});
