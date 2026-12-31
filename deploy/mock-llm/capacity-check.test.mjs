import assert from "node:assert/strict";
import test from "node:test";

import { averageCpu, countTokens, percentile } from "./capacity-check.mjs";

test("percentile picks the nearest rank", () => {
  const values = [1, 2, 3, 4, 5, 6, 7, 8, 9, 10];
  assert.equal(percentile(values, 50), 5);
  assert.equal(percentile(values, 95), 10);
  assert.equal(percentile(values, 5), 1);
  assert.equal(percentile([], 50), 0);
});

test("countTokens counts content deltas and carries a split line over", () => {
  const state = { buffer: "", tokens: 0 };
  const line = 'data: {"choices":[{"delta":{"content":"t0 "}}]}\n\n';
  countTokens(state, line.slice(0, 20));
  assert.equal(state.tokens, 0);
  countTokens(state, line.slice(20) + 'data: {"choices":[{"delta":{"role":"assistant"}}]}\n\n' + line);
  assert.equal(state.tokens, 2);
});

test("averageCpu is the CPU time over the wall time, and 0 without two readings", () => {
  const from = { at: 0, usage: { cpuSeconds: 1 } };
  const to = { at: 10_000, usage: { cpuSeconds: 6 } };
  assert.equal(averageCpu(from, to), 50);
  assert.equal(averageCpu({ at: 0, usage: null }, to), 0);
  assert.equal(averageCpu(from, { at: 0, usage: { cpuSeconds: 2 } }), 0);
});
