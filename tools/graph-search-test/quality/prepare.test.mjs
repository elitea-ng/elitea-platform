import { test } from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { scopeIds, smokeIds, readJsonl, SCOPES } from "./prepare.mjs";

const SET = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const manifest = JSON.parse(fs.readFileSync(path.join(SET, "corpus.json"), "utf8"));
const questions = readJsonl(path.join(SET, "questions.jsonl"));
const passages = readJsonl(path.join(SET, manifest.benchmark.file));
const ids = Object.fromEntries(SCOPES.map((s) => [s, new Set(scopeIds(s, questions, manifest, passages))]));

test("a smaller scope is inside a larger one", () => {
  for (const [small, large] of [["smoke", "tune"], ["tune", "core"], ["core", "full"]]) {
    for (const id of ids[small]) assert.ok(ids[large].has(id), `${id} of ${small} is not in ${large}`);
  }
});

test("every tuning question has all its documents in the tune scope, every question in core", () => {
  for (const q of questions) {
    if (q.split === "tune") for (const s of q.supporting) assert.ok(ids.tune.has(s.doc), `${q.id}: ${s.doc}`);
    for (const s of q.supporting) assert.ok(ids.core.has(s.doc), `${q.id}: ${s.doc}`);
  }
});

test("the smoke scope holds one question of each group of the tuning split", () => {
  const picked = smokeIds(questions);
  assert.deepEqual(picked.length, 3);
  for (const id of picked) assert.equal(questions.find((q) => q.id === id).split, "tune");
});

test("an unknown scope is refused", () => {
  assert.throws(() => scopeIds("everything", questions, manifest, passages));
});
