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
