#!/usr/bin/env node
import assert from "node:assert/strict";
import { test } from "node:test";

import { main, superseded } from "./ci-gate-superseded.mjs";

const pr = (number) => [{ number }];
const run = (id, over = {}) => ({ id, event: "pull_request", pull_requests: pr(7), ...over });

test("superseded only when the filter was cancelled and a newer run of the same PR exists", () => {
  assert.equal(superseded({ changes: "cancelled", runId: 10, prNumber: 7, runs: [run(10), run(11)] }), true);
});

test("not superseded: no newer run (a manual cancel of the only run, a filter timeout)", () => {
  assert.equal(superseded({ changes: "cancelled", runId: 10, prNumber: 7, runs: [run(10)] }), false);
  assert.equal(superseded({ changes: "cancelled", runId: 10, prNumber: 7, runs: [run(9), run(10)] }), false);
  assert.equal(superseded({ changes: "cancelled", runId: 10, prNumber: 7, runs: [] }), false);
});

test("not superseded: the newer run is another PR's, another event's, or has no PR link", () => {
  for (const r of [run(11, { pull_requests: pr(8) }), run(11, { event: "push" }), run(11, { pull_requests: [] }), run(11, { pull_requests: undefined })]) {
    assert.equal(superseded({ changes: "cancelled", runId: 10, prNumber: 7, runs: [run(10), r] }), false, JSON.stringify(r));
  }
});

test("a filter that failed, succeeded or is missing is never treated as superseded", () => {
  for (const changes of ["failure", "success", "skipped", undefined]) {
    assert.equal(superseded({ changes, runId: 10, prNumber: 7, runs: [run(10), run(11)] }), false, String(changes));
  }
});

test("no PR number (push, schedule) is never superseded", () => {
  for (const prNumber of [0, NaN, -1]) {
    assert.equal(superseded({ changes: "cancelled", runId: 10, prNumber, runs: [run(10), run(11)] }), false);
  }
});

const env = (over = {}) => ({
  NEEDS: JSON.stringify({ changes: { result: "cancelled" } }),
  GITHUB_REPOSITORY: "o/r", GITHUB_RUN_ID: "10", PR_NUMBER: "7", HEAD_REF: "b", GITHUB_TOKEN: "t", GITHUB_API_URL: "https://api.test",
  ...over,
});
function fakeFetch(runs, { failList = false } = {}) {
  const calls = [];
  const fetchImpl = async (url, init) => {
    calls.push(`${init?.method ?? "GET"} ${url.replace("https://api.test", "")}`);
    if (url.endsWith("/actions/runs/10")) return { ok: true, status: 200, json: async () => ({ workflow_id: 42 }) };
    if (url.includes("/actions/workflows/42/runs")) {
      if (failList) return { ok: false, status: 502, json: async () => ({}) };
      return { ok: true, status: 200, json: async () => ({ workflow_runs: runs }) };
    }
    if (url.endsWith("/force-cancel")) return { ok: false, status: 202, json: async () => null };
    throw new Error(`unexpected ${url}`);
  };
  return { calls, fetchImpl };
}
const quiet = () => {};
const noWait = async () => {};

test("main force-cancels its own run only when superseded", async () => {
  const f = fakeFetch([run(10), run(11)]);
  assert.equal(await main(env(), quiet, { fetchImpl: f.fetchImpl, wait: noWait }), 0);
  assert.ok(f.calls.includes("POST /repos/o/r/actions/runs/10/force-cancel"), f.calls.join("\n"));
});

test("main never cancels when no newer run exists, the listing failed, or the filter did not cancel", async () => {
  const cases = [
    [env(), fakeFetch([run(10)])],
    [env(), fakeFetch([], { failList: true })],
    [env({ NEEDS: JSON.stringify({ changes: { result: "failure" } }) }), fakeFetch([run(10), run(11)])],
    [env({ PR_NUMBER: "" }), fakeFetch([run(10), run(11)])],
  ];
  for (const [e, f] of cases) {
    assert.equal(await main(e, quiet, { fetchImpl: f.fetchImpl, wait: noWait }), 0);
    assert.equal(f.calls.some((c) => c.endsWith("/force-cancel")), false, f.calls.join("\n"));
  }
});
