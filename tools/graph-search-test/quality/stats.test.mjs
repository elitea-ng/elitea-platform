import { test } from "node:test";
import assert from "node:assert/strict";
import { points, strictPoints, rng, pairedBootstrap, passMarks, pairedSet, GROUPS, quantile, comparisons, searchTime } from "./stats.mjs";

function rows(kind, source, perVariant) {
  // perVariant: {A: [verdicts...], ...}; question i has the i-th verdict of each variant
  const out = [];
  const n = perVariant.A.length;
  for (let i = 0; i < n; i += 1) {
    for (const v of Object.keys(perVariant)) {
      out.push({ id: `${kind}-${source}-${i}`, kind, source, variant: v, verdict: perVariant[v][i], recall_context: 1, search_us: 1000 * (i + 1) });
    }
  }
  return out;
}

test("verdicts are points", () => {
  assert.equal(points("correct"), 1);
  assert.equal(points("partly"), 0.5);
  assert.equal(points("wrong"), 0);
  assert.equal(points("judge_failed"), null);
  assert.equal(strictPoints("partly"), 0);
  assert.equal(strictPoints(undefined), null);
});

test("the generator repeats for one seed and differs for another", () => {
  const a = rng(7);
  const b = rng(7);
  assert.deepEqual([a(), a(), a()], [b(), b(), b()]);
  assert.notEqual(rng(7)(), rng(8)());
});

test("quantile interpolates", () => {
  assert.equal(quantile([1, 2, 3, 4], 0.5), 2.5);
  assert.equal(quantile([5], 0.95), 5);
  assert.ok(Number.isNaN(quantile([], 0.5)));
});

test("a bootstrap of equal differences has a zero-width interval and repeats", () => {
  const r = pairedBootstrap([10, 10, 10, 10], { seed: 3, resamples: 200 });
  assert.equal(r.mean, 10);
  assert.equal(r.lo, 10);
  assert.equal(r.hi, 10);
  const x = pairedBootstrap([0, 20, -10, 30, 5, 5], { seed: 3, resamples: 500 });
  const y = pairedBootstrap([0, 20, -10, 30, 5, 5], { seed: 3, resamples: 500 });
  assert.deepEqual(x, y);
  assert.ok(x.lo < x.mean && x.mean < x.hi);
});

test("a question without a verdict for a variant leaves the pairs, not the other variants", () => {
  const r = rows("multi", "platform-docs", { A: ["wrong", "wrong"], B: ["wrong", "wrong"], C: ["correct", "judge_failed"], D: ["correct", "correct"] });
  const set = pairedSet(r, GROUPS[0][1]);
  assert.equal(set.length, 1);
});

test("C clearly better than A and B passes the multi mark; the same mean without a clear interval does not", () => {
  const n = 40;
  const wrongs = Array(n).fill("wrong");
  const good = Array.from({ length: n }, (_, i) => (i < 30 ? "correct" : "wrong"));
  const multi = rows("multi", "platform-docs", { A: wrongs, B: wrongs, C: good, D: wrongs });
  const simple = rows("simple", "platform-docs", { A: good, B: good, C: good, D: good });
  const result = passMarks([...multi, ...simple], { seed: 1, resamples: 500 });
  assert.equal(result.multi.pass, true);
  assert.equal(result.multi.winner, "C");
  assert.equal(result.multi.better_of_a_and_b, "A");
  assert.equal(result.simple.pass.C, true);
  // two questions only: the mean is +50 but the interval reaches zero
  const few = rows("multi", "platform-docs", { A: ["wrong", "correct"], B: ["wrong", "wrong"], C: ["correct", "correct"], D: ["wrong", "wrong"] });
  const small = passMarks([...few, ...simple], { seed: 1, resamples: 500 });
  assert.equal(small.multi.against.C.mean, 50);
  assert.equal(small.multi.pass, false);
});

test("the simple mark refuses a variant more than 2 points below A", () => {
  const n = 50;
  const all = Array(n).fill("correct");
  const worse = Array.from({ length: n }, (_, i) => (i < 46 ? "correct" : "wrong"));
  const multi = rows("multi", "platform-docs", { A: all, B: all, C: all, D: all });
  const simple = rows("simple", "platform-docs", { A: all, B: all, C: worse, D: all });
  const result = passMarks([...multi, ...simple], { seed: 1, resamples: 200 });
  assert.equal(result.simple.pass.C, false);
  assert.equal(result.simple.pass.D, true);
});

test("the report holds every pair for every group and the search time", () => {
  const r = rows("multi", "benchmark", { A: ["correct", "wrong"], B: ["correct", "wrong"], C: ["correct", "wrong"], D: ["correct", "wrong"] });
  const c = comparisons(r, { seed: 1, resamples: 50 });
  assert.equal(c.length, GROUPS.length);
  assert.deepEqual(Object.keys(c[0].differences), ["B-A", "C-A", "D-A", "C-B", "D-B", "D-C"]);
  assert.equal(searchTime(r).A.n, 2);
});

import { mergeRepeats, spread, againstAgent, chunkDiagnosis, chunkRecallTable, judgeableTable, variantsIn } from "./stats.mjs";

function six(kind, verdicts) {
  // verdicts: {A: [...], ..., F: [...]}; extra fields of the rows for the chunk level
  const out = [];
  const n = verdicts.A.length;
  for (let i = 0; i < n; i += 1) {
    for (const v of Object.keys(verdicts)) {
      out.push({
        id: `${kind}-${i}`, kind, source: "platform-docs", variant: v, verdict: verdicts[v][i],
        supporting: ["d"], supports_judgeable: 1, supports_in_context: v === "C" && i % 2 ? 0 : 1,
        supports_in_returned: 1, chunk_recall_context: v === "C" && i % 2 ? 0 : 1, chunk_recall_returned: 1,
        support_ranks: [v === "C" ? 8 : 2], context_chunks: 6, returned_chunks: 10, searches: v === "F" ? 2 : 0, calls: 1,
      });
    }
  }
  return out;
}

const all = (v) => ({ A: v, B: v, C: v, D: v, E: v, F: v });

test("variants are the ones that have rows; F is never a pass mark", () => {
  const r = six("simple", all(["correct", "wrong"]));
  assert.deepEqual(variantsIn(r), ["A", "B", "C", "D", "E", "F"]);
  const only = r.filter((x) => x.variant !== "F");
  assert.deepEqual(variantsIn(only), ["A", "B", "C", "D", "E"]);
  const set = pairedSet(only, GROUPS[3][1]);
  assert.equal(set.length, 2);
});

test("repeats merge into cells whose score is the mean of the repeats", () => {
  const one = six("simple", all(["correct", "wrong"]));
  const two = six("simple", all(["wrong", "wrong"]));
  const merged = mergeRepeats([one, two]);
  assert.equal(merged.length, one.length);
  const set = pairedSet(merged, GROUPS[3][1]);
  assert.deepEqual(set.map((q) => q.scores.A), [0.5, 0]);
  const sp = spread([one, two]);
  const simple = sp.groups.find((g) => g.group === "simple").variants.A;
  assert.equal(simple.lowest, 0);
  assert.equal(simple.highest, 50);
  assert.equal(sp.verdict_flips.A.differing, 1);
});

test("the best variant is compared with F and beats it only with an interval above zero", () => {
  const n = 40;
  const good = Array.from({ length: n }, (_, i) => (i < 30 ? "correct" : "wrong"));
  const bad = Array(n).fill("wrong");
  const r = six("multi", { A: bad, B: bad, C: bad, D: bad, E: good, F: bad });
  const a = againstAgent(r, { seed: 1, resamples: 300 });
  assert.equal(a.multi.best_of_a_to_e.variant, "E");
  assert.ok(a.multi.best_of_a_to_e.beats);
  const same = six("multi", all(good));
  assert.ok(!againstAgent(same, { seed: 1, resamples: 300 }).multi.best_of_a_to_e.beats);
  assert.equal(againstAgent(r.filter((x) => x.variant !== "F")), null);
});

test("the chunk level counts where the supporting chunk was and what that cost", () => {
  const r = six("simple", { A: ["correct", "correct"], B: ["correct", "correct"], C: ["correct", "wrong"], D: ["correct", "correct"], E: ["correct", "correct"], F: ["correct", "correct"] });
  const d = chunkDiagnosis(r).C;
  assert.equal(d.cells, 2);
  assert.equal(d.in_prompt, 1);
  assert.equal(d.returned_but_cut, 1);
  assert.equal(d.points_when_in_prompt, 100);
  assert.equal(d.points_when_not_in_prompt, 0);
  assert.equal(d.median_support_rank, 8);
  const t = chunkRecallTable(r).find((x) => x.group === "simple").recall;
  assert.equal(t.A, 100);
  assert.equal(t.C, 50);
  const j = judgeableTable(r).find((x) => x.group === "simple");
  assert.equal(j.judgeable_supports, 2);
});

test("F counts as measured only when half of its answers searched", async () => {
  const { agentMeasured } = await import("./stats.mjs");
  const row = (searches) => ({ variant: "F", searches });
  assert.equal(agentMeasured([row(0), row(0), row(1)]).measured, false);
  assert.equal(agentMeasured([row(0), row(2)]).measured, true);
  assert.equal(agentMeasured([{ variant: "A" }]), null);
});
