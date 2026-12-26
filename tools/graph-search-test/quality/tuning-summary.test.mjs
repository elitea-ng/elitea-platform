import { test } from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { summaryRow, overrides, table } from "./tuning-summary.mjs";

function runDir(settings, rows) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "gq-tuning-"));
  fs.writeFileSync(path.join(dir, "settings.json"), JSON.stringify(settings));
  fs.writeFileSync(path.join(dir, "results.jsonl"), rows.map((r) => JSON.stringify(r)).join("\n") + "\n");
  return dir;
}

test("only the settings a run set are listed", () => {
  assert.equal(overrides({ name: "t", frozen: false }), "defaults");
  assert.equal(overrides({ name: "t", top_chunks: 6, query_instruction: false }), "top_chunks=6, query_instruction=false");
});

test("a retrieval-only run has recall and no correct answers", () => {
  const rows = ["A", "B", "C", "D"].map((v, i) => ({ id: "q1", kind: "multi", source: "platform-docs", variant: v, recall_context: (i + 1) / 4, verdict: "not_judged" }));
  const dir = runDir({ name: "tune-x", seed_limit: 20 }, rows);
  const line = summaryRow(dir);
  assert.match(line, /^\| tune-x \| seed_limit=20 \| 25\.0 \/ 50\.0 \/ 75\.0 \/ 100\.0 \| - \/ - \/ - \/ - \| - \/ - \/ - \/ - \| - \/ - \/ - \/ - \| - \| - \|$/);
  assert.ok(table([dir]).split("\n").length === 3);
});

test("a run that asked the model has correct answers", () => {
  const rows = ["A", "B", "C", "D"].map((v) => ({ id: "q1", kind: "multi", source: "platform-docs", variant: v, recall_context: 1, verdict: v === "A" ? "wrong" : "correct" }));
  const dir = runDir({ name: "tune-y" }, rows);
  assert.match(summaryRow(dir), /0\.0 \/ 100\.0 \/ 100\.0 \/ 100\.0 \(n=1\)/);
});
