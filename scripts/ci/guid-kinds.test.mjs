import assert from "node:assert/strict";
import { test } from "node:test";

import { activeKinds, parseConstants, parseKindTable, readKindTable, splitTable } from "./guid-kinds.mjs";

const CONSTANTS = parseConstants([`const (\n\tKindA = "a"\n\tKindB = "b"\n)\nconst thing = "shared.things"\nvar x = 3\n`]);

const table = (lines) => `package x\n\nvar kindTable = []KindSpec{\n${lines.join("\n")}\n}\n\nfunc other() {}\n`;
const filler = Array.from({ length: 20 }, (_, i) => `\t{Name: "k${i}", Table: "t${i}", InMap: true},`);

test("string constants of the package are read, other lines are not", () => {
  assert.deepEqual(CONSTANTS, { KindA: "a", KindB: "b", thing: "shared.things" });
});

test("an entry of kindTable is read with its flags and its constants", () => {
  const kinds = parseKindTable(
    table([...filler, `\t{Name: KindA, Global: true, Table: thing, Shared: true, InMap: true, KeepSeq: true, GUIDColumn: "guid", Optional: true}, // a note, with a comma`]),
    CONSTANTS,
  );
  const a = kinds.find((k) => k.name === "a");
  assert.deepEqual(
    { global: a.global, table: a.table, shared: a.shared, inMap: a.inMap, keepSeq: a.keepSeq, guidColumn: a.guidColumn, optional: a.optional, selfScoped: a.selfScoped },
    { global: true, table: "shared.things", shared: true, inMap: true, keepSeq: true, guidColumn: "guid", optional: true, selfScoped: false },
  );
  assert.equal(kinds.find((k) => k.name === "k3").guidColumn, "uuid");
});

test("a field that kindTable gains must be taught to the reader, and a constant must exist", () => {
  assert.throws(() => parseKindTable(table([...filler, `\t{Name: KindA, Table: "t", Flavour: "x"},`]), CONSTANTS), /Flavour/);
  assert.throws(() => parseKindTable(table([...filler, `\t{Name: Missing, Table: "t"},`]), CONSTANTS), /Missing/);
  assert.throws(() => parseKindTable(table([...filler, `\t{Name: KindA, Table: "t"},`, `\t{Name: KindA, Table: "u"},`]), CONSTANTS), /twice/);
  assert.throws(() => parseKindTable("package x\n", CONSTANTS), /kindTable/);
});

test("kinds.go of this tree is read: the first nine, the identity kinds and the last story", () => {
  const kinds = readKindTable();
  const names = kinds.map((k) => k.name);
  for (const want of ["project", "agent", "chat", "configuration", "user", "token", "message_item", "eval_result", "release", "listing_feedback", "stored_object"]) {
    assert.ok(names.includes(want), want);
  }
  assert.equal(new Set(names).size, names.length);
  assert.ok(kinds.length >= 90, `${kinds.length} kinds`);
  const project = kinds.find((k) => k.name === "project");
  assert.deepEqual([project.global, project.selfScoped, project.table], [true, true, "centry.project"]);
  assert.equal(kinds.find((k) => k.name === "token").guidColumn, "guid");
  assert.equal(kinds.find((k) => k.name === "canvas_item").parent, "message_item");
  assert.equal(activeKinds(kinds).length, kinds.length, "no kind waits for a story");
});

test("a shared table is split into schema and table, a project table has no schema", () => {
  assert.deepEqual(splitTable({ shared: true, table: "elitea_storage.buckets" }), { schema: "elitea_storage", table: "buckets" });
  assert.deepEqual(splitTable({ shared: false, table: "applications" }), { schema: null, table: "applications" });
});
