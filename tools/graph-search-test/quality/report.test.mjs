import { test } from "node:test";
import assert from "node:assert/strict";
import { verdictSample, sampleMarkdown, analyse, reportMarkdown, SAMPLE_SIZE } from "./report.mjs";

function rows(n) {
  const out = [];
  for (let i = 0; i < n; i += 1) {
    for (const v of ["A", "B", "C", "D"]) {
      out.push({
        id: `q${i}`, kind: i % 2 ? "multi" : "simple", source: "platform-docs", variant: v,
        verdict: ["correct", "partly", "wrong"][(i + v.charCodeAt(0)) % 3], reason: "r", answer: `answer ${i}${v}`,
        recall_context: 0.5, recall_returned: 0.7, search_us: 1000 + i, calls: 2, prompt_tokens: 100, completion_tokens: 50, reasoning_tokens: 10, model_seconds: 3,
      });
    }
  }
  return out;
}

test("the sample has 40 verdicts, repeats for the seed and holds each row once", () => {
  const r = rows(60);
  const a = verdictSample(r);
  const b = verdictSample(r);
  assert.equal(a.length, SAMPLE_SIZE);
  assert.deepEqual(a.map((x) => x.id + x.variant), b.map((x) => x.id + x.variant));
  assert.equal(new Set(a.map((x) => x.id + x.variant)).size, SAMPLE_SIZE);
});

test("the sample for a person does not show the variant before the key", () => {
  const r = rows(60);
  const picked = verdictSample(r, 5);
  const questions = new Map(r.map((x) => [x.id, { question: "Q?", answer: "A." }]));
  const md = sampleMarkdown(picked, questions);
  const [body, key] = md.split("## Key");
  assert.ok(!/variant [ABCD]/i.test(body));
  assert.ok(key.includes("| 1 |"));
});

test("a row without a verdict or an answer is not in the sample", () => {
  const r = rows(3);
  r[0].verdict = "judge_failed";
  r[1].answer = "";
  const picked = verdictSample(r, 100);
  assert.ok(!picked.includes(r[0]) && !picked.includes(r[1]));
});

test("the report names every pass mark and the limit of the judge", () => {
  const r = rows(60);
  const md = reportMarkdown(analyse(r, { extraction: null, run: { name: "t", split: "tune", settings_sha256: "x", frozen: false, summary: { left_out: [] } } }));
  for (const needle of ["## Pass marks", "Multi-document questions", "Simple questions", "Search time", "Visibility", "same model", "not frozen"]) {
    assert.ok(md.includes(needle), needle);
  }
});

import { mergeRepeats } from "./stats.mjs";

test("the sample is stratified by verdict, one cell per question, and the same for the same seed", () => {
  const verdicts = ["correct", "correct", "correct", "partly", "wrong"];
  const mk = () => Array.from({ length: 90 }, (_, i) => ({
    id: `q${i % 45}`, variant: "ABCDEF"[i % 6], kind: i % 3 === 0 ? "multi" : "simple", source: i % 2 ? "x" : "y",
    verdict: verdicts[i % 5], answer: "an answer", reason: "r",
  }));
  const merged = mergeRepeats([mk(), mk()]);
  const picked = verdictSample(merged, 12);
  assert.equal(picked.length, 12);
  const by = (v) => picked.filter((r) => r.verdict === v).length;
  assert.deepEqual([by("correct"), by("partly"), by("wrong")], [4, 4, 4]);
  assert.equal(new Set(picked.map((r) => r.id)).size, 12);
  assert.deepEqual(verdictSample(merged, 12).map((r) => r.id), picked.map((r) => r.id));
  const md = sampleMarkdown(picked, new Map());
  assert.ok(md.includes("stratified"));
  assert.ok(md.includes("no second model"));
});

test("a repeated run reports the spread, the chunk level and F", () => {
  const mk = (flip) => rows(60).flatMap((r) => [r]).concat(rows(60).filter((r) => r.variant === "A").map((r) => ({ ...r, variant: "E" }))).concat(rows(60).filter((r) => r.variant === "A").map((r) => ({ ...r, variant: "F", searches: 2 }))).map((r) => (flip && r.id === "q1" ? { ...r, verdict: "wrong" } : r));
  const a = mk(false);
  const b = mk(true);
  const analysis = analyse(mergeRepeats([a, b]), { extraction: null, run: { name: "t", split: "tune", summary: { left_out: [] } }, repeats: [a, b] });
  const md = reportMarkdown(analysis);
  for (const needle of ["## Noise: the repeats", "at the level of the chunk", "## F, the model that searches by itself", "beats F", "no second model"]) {
    assert.ok(md.includes(needle), needle);
  }
});
