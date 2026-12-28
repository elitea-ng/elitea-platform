import assert from "node:assert/strict";
import { test } from "node:test";

import { COUNTS_SQL, accountProblems, checkHiddenProject, hiddenProjectPending, hiddenProjectProblems, newAccountsSql, parseCounts, parseMarkers } from "./guid-hidden-project.mjs";

const ready = [{ guid: "a", ready: true, row: true, schema: true }];
const before = { projects: 13, schemas: 13 };
const good = { projects: 14, guidSchemas: 14, numberedSchemas: 0 };

test("exactly one more project and one more schema, the marker ready, nothing missing: no problem", () => {
  assert.deepEqual(hiddenProjectProblems({ before, after: good, markers: ready, missing: [] }), []);
});

test("a schema with no project is a problem, not an acceptable extra", () => {
  const problems = hiddenProjectProblems({ before, after: { ...good, guidSchemas: 15 }, markers: ready, missing: [] });
  assert.equal(problems.length, 1);
  assert.match(problems[0], /15 project schemas, 13 before/);
});

test("two more projects is a problem, and so is none", () => {
  assert.match(hiddenProjectProblems({ before, after: { ...good, projects: 15 }, markers: ready, missing: [] })[0], /15 projects/);
  assert.match(hiddenProjectProblems({ before, after: { ...good, projects: 13 }, markers: ready, missing: [] })[0], /13 projects/);
});

test("the marker must be one, ready, with its row and its schema", () => {
  assert.match(hiddenProjectProblems({ before, after: good, markers: [], missing: [] }).join(), /0 hidden project markers/);
  assert.match(hiddenProjectProblems({ before, after: good, markers: [...ready, ...ready], missing: [] }).join(), /2 hidden project markers/);
  assert.match(hiddenProjectProblems({ before, after: good, markers: [{ ...ready[0], ready: false }], missing: [] }).join(), /no ready_at/);
  assert.match(hiddenProjectProblems({ before, after: good, markers: [{ ...ready[0], row: false }], missing: [] }).join(), /no row/);
  assert.match(hiddenProjectProblems({ before, after: good, markers: [{ ...ready[0], schema: false }], missing: [] }).join(), /no schema/);
});

test("an old project that lost its row or schema, and a numbered schema, are problems", () => {
  assert.match(hiddenProjectProblems({ before, after: good, markers: ready, missing: ["x", "y"] }).join(), /2 projects of the old release/);
  assert.match(hiddenProjectProblems({ before, after: { ...good, numberedSchemas: 1 }, markers: ready, missing: [] }).join(), /named by a number/);
});

test("the pending state is no marker or a marker not ready", () => {
  assert.equal(hiddenProjectPending([]), true);
  assert.equal(hiddenProjectPending([{ ...ready[0], ready: false }]), true);
  assert.equal(hiddenProjectPending(ready), false);
});

test("the outputs are parsed", () => {
  assert.deepEqual(parseCounts("14|14|0\n"), { projects: 14, guidSchemas: 14, numberedSchemas: 0 });
  assert.deepEqual(parseMarkers("abc|true|true|false\n"), [{ guid: "abc", ready: true, row: true, schema: false }]);
  assert.deepEqual(parseMarkers(""), []);
});

test("checkHiddenProject waits for the marker, then reports one check", async () => {
  let asked = 0;
  const sql = (_db, text) => {
    if (text.includes("admin_assistant_project m")) return asked++ < 2 ? "" : "a|true|true|true";
    if (text.includes("guid_number_map")) return "";
    return "14|14|0";
  };
  const items = [];
  const report = { check: (name, ok, detail) => items.push({ name, ok, detail }) };
  const wait = async (fn) => {
    for (let i = 0; i < 5; i += 1) if (fn()) return true;
    throw new Error("timed out");
  };
  const problems = await checkHiddenProject(sql, report, { before, label: "upgrade", wait });
  assert.deepEqual(problems, []);
  assert.equal(items.length, 1);
  assert.equal(items[0].ok, true);
});

test("checkHiddenProject fails when the hidden project is never ready", async () => {
  const sql = (_db, text) => (text.includes("admin_assistant_project m") ? "" : text.includes("guid_number_map") ? "" : "13|13|0");
  const items = [];
  const report = { check: (name, ok, detail) => items.push({ name, ok, detail }) };
  await checkHiddenProject(sql, report, { before, label: "upgrade", wait: async () => { throw new Error("timed out"); } });
  assert.equal(items[0].ok, false);
  assert.match(items[0].detail, /not ready in time/);
});

test("without the counts of the old release the marker and the old projects are still checked", () => {
  assert.deepEqual(hiddenProjectProblems({ before: null, after: good, markers: ready, missing: [] }), []);
  assert.match(hiddenProjectProblems({ before: null, after: good, markers: [], missing: [] }).join(), /0 hidden project markers/);
});

test("only the account of the hidden project and the account of the platform may be new", () => {
  const guid = "01e51f00-0000-7000-8000-000000000001";
  assert.deepEqual(accountProblems("", guid), []);
  assert.deepEqual(accountProblems(`system@centry.user\nsystem_user_${guid}@centry.user\n`, guid), []);
  assert.equal(accountProblems("system_user_01e51f00-0000-7000-8000-000000000002@centry.user", guid).length, 1);
  assert.equal(accountProblems("someone@example.com", guid).length, 1);
});

test("the query of new accounts names only ids that were not there before", () => {
  const [a, b] = ["01e51f00-0000-7000-8000-000000000001", "01e51f00-0000-7000-8000-000000000002"];
  assert.equal(newAccountsSql(new Set([a]), new Set([a])), null);
  const text = newAccountsSql(new Set([a]), new Set([a, b]));
  assert.ok(text.includes(b));
  assert.ok(!text.includes(a));
});

test("a GUID that holds digits only is not an old number", () => {
  const numbered = new RegExp(/'(\^p_\[0-9\]\{[^']+)'/.exec(COUNTS_SQL)[1]);
  assert.ok(numbered.test("p_1") && numbered.test("p_9223372036854775807"));
  assert.ok(!numbered.test("p_00000000000040008000000000000099"));
});
