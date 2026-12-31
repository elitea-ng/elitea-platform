// Scenarios for ci-gate.mjs and tier-changes.mjs: what each verdict says for a
// draft, a failure, a path-filtered skip and a heavy job that never ran.

import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { test } from "node:test";

import { didNotPass, evaluate, main, TIERS_FILE } from "./ci-gate.mjs";
import { computeRun, fastTierAlreadyPassed, patternToRegExp, reaches, withFastReused } from "./tier-changes.mjs";

const tiers = {
  jobs: {
    a: { tier: "fast", paths: ["a/**"] },
    b: { tier: "fast", paths: null },
    h: { tier: "heavy", paths: ["h/**"] },
    g: { tier: "heavy", paths: ["g/**"] },
  },
};
const needs = (over = {}) => ({
  changes: { result: "success" },
  "fast-gate": { result: "success" },
  a: { result: "success" },
  b: { result: "success" },
  h: { result: "success" },
  g: { result: "skipped" },
  ...over,
});
const run = { a: true, b: true, h: true, g: false };

test("everything that should run passed: the verdict is green, a path-filtered skip counts", () => {
  assert.deepEqual(evaluate({ stage: "final", needs: needs(), run, draft: false, tiers }), { ok: true, problems: [], noRunner: [], notRun: [], notices: [] });
});

test("a draft fails ci-gate with the word draft, and names no heavy job as missing", () => {
  const result = evaluate({ stage: "final", needs: needs({ h: { result: "skipped" }, "fast-gate": { result: "success" } }), run, draft: true, tiers });
  assert.equal(result.ok, false);
  assert.match(result.problems[0], /^draft:/);
  assert.equal(result.problems.length, 1);
});

test("the fast stage passes for a draft: only the fast jobs count", () => {
  const result = evaluate({ stage: "fast", needs: { changes: { result: "success" }, a: { result: "success" }, b: { result: "success" } }, run, draft: true, tiers });
  assert.equal(result.ok, true);
});

test("a failed or cancelled job fails the gate", () => {
  for (const result of ["failure", "cancelled"]) {
    const out = evaluate({ stage: "final", needs: needs({ a: { result } }), run, draft: false, tiers });
    assert.equal(out.ok, false);
    assert.match(out.problems.join("\n"), new RegExp(`a: ${result}`));
  }
});

test("a cancelled path filter still fails the gate (#3476): a superseded run cancels itself first", () => {
  // A superseded run ends cancelled (grey) in ci-gate-superseded.mjs before this
  // verdict runs. Here a cancelled filter is never leniency: a filter cancelled on
  // its own (a timeout, the only run cancelled by hand) reached no verdict, and
  // passing it would be green by absence.
  for (const stage of ["fast", "final"]) {
    for (const changes of [{ result: "cancelled" }, { result: "failure" }, undefined]) {
      const out = evaluate({ stage, needs: needs({ changes }), run, draft: false, tiers });
      assert.equal(out.ok, false, JSON.stringify({ stage, changes }));
      assert.match(out.problems.join("\n"), /changes: .* the path filter did not produce a verdict/);
    }
  }
});

test("a failed, cancelled or abandoned job fails the gate when the API gave no answer", () => {
  // `abandoned` is what `needs.<job>.result` reads for a job GitHub never gave a runner,
  // and for its calling job (run 49859250761, #3979). It is a result, not an absence.
  for (const result of ["failure", "cancelled", "abandoned", "some-new-word"]) {
    assert.equal(didNotPass(result), true, result);
    const out = evaluate({ stage: "final", needs: needs({ h: { result, outputs: {} } }), run, draft: false, tiers });
    assert.equal(out.ok, false);
    assert.deepEqual(out.problems, [`h: ${result}`]);
  }
  for (const result of ["success", "skipped", undefined]) assert.equal(didNotPass(result), false, String(result));
});

test("a job that did not pass is decided by the API's verdict: pass passes, no-runner is neither green nor red, fail fails", () => {
  const n = needs({ h: { result: "abandoned", outputs: {} } });
  const pass = evaluate({ stage: "final", needs: n, run, draft: false, tiers, attempts: { h: { verdict: "pass", why: ["x: never acquired by a runner; the second attempt ran and passed"] } } });
  assert.equal(pass.ok, true);
  assert.deepEqual(pass.problems, []);
  assert.match(pass.notices[0], /^h: abandoned, but nothing failed/);
  const grey = evaluate({ stage: "final", needs: n, run, draft: false, tiers, attempts: { h: { verdict: "no-runner", why: ["x: never acquired by a runner either"] } } });
  assert.equal(grey.ok, false);
  assert.deepEqual(grey.problems, []);
  assert.match(grey.noRunner[0], /^h: abandoned \(x: never acquired/);
  // No macOS or Windows machine: the gate passes, and says what was not tested.
  const notRun = evaluate({ stage: "final", needs: n, run, draft: false, tiers, attempts: { h: { verdict: "not-run", why: ["x: never acquired by a runner either"] } } });
  assert.equal(notRun.ok, true);
  assert.deepEqual(notRun.notRun, ["h: not tested on macOS or Windows (x: never acquired by a runner either)"]);
  const notRunAndFailed = evaluate({ stage: "final", needs: needs({ h: { result: "abandoned" }, a: { result: "failure" } }), run, draft: false, tiers, attempts: { h: { verdict: "not-run", why: [] } } });
  assert.equal(notRunAndFailed.ok, false);
  assert.deepEqual(notRunAndFailed.problems, ["a: failure"]);
  const fail = evaluate({ stage: "final", needs: n, run, draft: false, tiers, attempts: { h: { verdict: "fail", why: ["x: failure"] } } });
  assert.deepEqual(fail.problems, ["h: abandoned (x: failure)"]);
  // Capacity in one workflow never hides a failure in another.
  const both = evaluate({ stage: "final", needs: needs({ h: { result: "abandoned" }, a: { result: "failure" } }), run, draft: false, tiers, attempts: { h: { verdict: "no-runner", why: [] } } });
  assert.deepEqual(both.problems, ["a: failure"]);
  // A called workflow's own `verdict` output decides nothing any more (it is empty when abandoned).
  assert.equal(evaluate({ stage: "final", needs: needs({ h: { result: "failure", outputs: { verdict: "pass" } } }), run, draft: false, tiers }).ok, false);
});

const gateEnv = (over = {}) => ({
  NEEDS: JSON.stringify({ changes: { result: "success" }, "fast-gate": { result: "success" }, "ci-desktop": { result: "abandoned", outputs: {} } }),
  RUN: JSON.stringify({ "ci-desktop": true }),
  DRAFT: "false",
  GITHUB_TOKEN: "t",
  GITHUB_REPOSITORY: "o/r",
  GITHUB_RUN_ID: "49859250761",
  ...over,
});
const desktopJobs = (second, labels = ["macos-latest"]) => [
  { id: 11, name: "ci-desktop / Host (fmt, clippy, tests) + desktop web build", status: "completed", conclusion: "cancelled", runner_name: "", steps: [], labels },
  { id: 12, name: "ci-desktop / Host (fmt, clippy, tests) + desktop web build — second attempt (the first got no runner)", status: "completed", labels, ...second },
];
const NOT_ACQUIRED_NOTE = [{ annotation_level: "failure", message: "The job was not acquired by Runner of type hosted even after multiple attempts" }];
const fakeGitHub = (jobs, calls) => async (url, init) => {
  calls.push(`${init?.method ?? "GET"} ${url}`);
  if (url.includes("/force-cancel")) return { ok: true, status: 202, json: async () => null };
  if (url.includes("/jobs")) return { ok: true, status: 200, json: async () => ({ jobs }) };
  if (url.includes("/check-runs/")) return { ok: true, status: 200, json: async () => NOT_ACQUIRED_NOTE };
  return { ok: false, status: 404 };
};
const quiet = () => {};

test("main: never acquired, second attempt passed — the gate passes with a notice (no cancel)", async () => {
  {
    // The real tiers: every job skipped by the filter except ci-desktop, which did not pass.
    const ids = Object.keys(JSON.parse(fs.readFileSync(TIERS_FILE, "utf8")).jobs);
    const run = Object.fromEntries(ids.map((id) => [id, false]));
    run["ci-desktop"] = true;
    const needsAll = Object.fromEntries(ids.map((id) => [id, { result: "skipped" }]));
    const env = gateEnv({ NEEDS: JSON.stringify({ ...needsAll, changes: { result: "success" }, "fast-gate": { result: "success" }, "ci-desktop": { result: "abandoned", outputs: {} } }), RUN: JSON.stringify(run) });
    const calls = [];
    const logs = [];
    const code = await main(env, (l) => logs.push(l), quiet, { argv: ["node", "x", "final"], fetchImpl: fakeGitHub(desktopJobs({ conclusion: "success", runner_name: "r", steps: [{}] }), calls), wait: async () => {} });
    assert.equal(code, 0);
    assert.ok(!calls.some((c) => c.includes("force-cancel")));
    assert.ok(logs.some((l) => /::notice::ci-desktop: abandoned, but nothing failed/.test(l)));

    // Never acquired twice on macOS: the gate passes, warns, and cancels nothing.
    const never = { conclusion: "cancelled", runner_name: "", steps: [] };
    const callsMac = [];
    const logsMac = [];
    assert.equal(await main(env, (l) => logsMac.push(l), quiet, { argv: ["node", "x", "final"], fetchImpl: fakeGitHub(desktopJobs(never), callsMac), wait: async () => {} }), 0);
    assert.ok(!callsMac.some((c) => c.includes("force-cancel")));
    assert.ok(logsMac.some((l) => /::warning::ci-desktop: not tested on macOS or Windows/.test(l)), logsMac.join("\n"));

    // Never acquired twice on Linux: the gate cancels its own run (grey), and fails only if the cancel never lands.
    const calls2 = [];
    const code2 = await main(env, quiet, quiet, { argv: ["node", "x", "final"], fetchImpl: fakeGitHub(desktopJobs(never, ["ubuntu-latest"]), calls2), wait: async () => {} });
    assert.ok(calls2.some((c) => c === "POST https://api.github.com/repos/o/r/actions/runs/49859250761/force-cancel"), calls2.join("\n"));
    assert.equal(code2, 1);

    // The second attempt ran and failed: red, no cancel.
    const calls3 = [];
    const code3 = await main(env, quiet, quiet, { argv: ["node", "x", "final"], fetchImpl: fakeGitHub(desktopJobs({ conclusion: "failure", runner_name: "r", steps: [{}] }), calls3), wait: async () => {} });
    assert.equal(code3, 1);
    assert.ok(!calls3.some((c) => c.includes("force-cancel")));

    // The API failed: no answer, so red, no cancel.
    const calls4 = [];
    const code4 = await main(env, quiet, quiet, { argv: ["node", "x", "final"], fetchImpl: async (u) => (calls4.push(u), { ok: false, status: 502 }), wait: async () => {} });
    assert.equal(code4, 1);
    assert.ok(!calls4.some((c) => c.includes("force-cancel")));

    // No token (a fork): no lookup, red.
    assert.equal(await main({ ...env, GITHUB_TOKEN: "" }, quiet, quiet, { argv: ["node", "x", "final"], fetchImpl: async () => assert.fail("no call"), wait: async () => {} }), 1);
  }
});

test("a heavy job that should have run but is skipped is missing", () => {
  const out = evaluate({ stage: "final", needs: needs({ h: { result: "skipped" }, "fast-gate": { result: "failure" } }), run, draft: false, tiers });
  assert.equal(out.ok, false);
  assert.match(out.problems.join("\n"), /h: missing \(skipped; the fast tier did not pass\)/);
});

test("a fast job that should have run but was skipped is missing", () => {
  const out = evaluate({ stage: "fast", needs: { changes: { result: "success" }, a: { result: "skipped" }, b: { result: "success" } }, run, draft: false, tiers });
  assert.equal(out.ok, false);
  assert.match(out.problems.join("\n"), /a: missing/);
});

test("a failed path filter fails every gate", () => {
  const out = evaluate({ stage: "fast", needs: { changes: { result: "failure" } }, run: {}, draft: false, tiers });
  assert.equal(out.ok, false);
  assert.match(out.problems[0], /^changes: failure/);
});

test("a job the gate does not need is named", () => {
  const n = needs();
  delete n.g;
  const out = evaluate({ stage: "final", needs: n, run, draft: false, tiers });
  assert.match(out.problems.join("\n"), /g: not in the gate's needs/);
});

test("patterns: ** crosses directories, * does not, ! excludes, last match wins", () => {
  assert.ok(patternToRegExp("libs/rust/**").test("libs/rust/a/b.rs"));
  assert.ok(!patternToRegExp("libs/rust/**").test("libs/go/a.rs"));
  assert.ok(patternToRegExp("scripts/runtime/*code*").test("scripts/runtime/run_code.py"));
  assert.ok(!patternToRegExp("scripts/runtime/*code*").test("scripts/runtime/x/code.py"));
  assert.ok(patternToRegExp("services/elitea-main/cmd/elitea-main/event_stream_nats*.go").test("services/elitea-main/cmd/elitea-main/event_stream_nats_x.go"));
  assert.ok(patternToRegExp("go.work").test("go.work"));
  assert.ok(!patternToRegExp("go.work").test("goxwork"));
  const helm = ["deploy/helm/**", "!deploy/helm/tests/**", "!deploy/helm/**/*.md"];
  assert.ok(reaches(["deploy/helm/elitea/values.yaml"], helm));
  assert.ok(!reaches(["deploy/helm/tests/a.yaml"], helm));
  assert.ok(!reaches(["deploy/helm/elitea/README.md"], helm));
  assert.ok(reaches(["anything"], null));
});

test("computeRun: an `unless` job does not run where the job it names does", () => {
  const t = { always: ["scripts/ci/tier-paths.json"], jobs: { go: { tier: "fast", paths: ["svc/**"] }, contract: { tier: "fast", paths: ["svc/tests/contract/**", "contract.yml"], unless: "go" } } };
  assert.deepEqual(computeRun(t, ["svc/tests/contract/a_test.go"]), { go: true, contract: false });
  assert.deepEqual(computeRun(t, ["contract.yml"]), { go: false, contract: true });
  assert.deepEqual(computeRun(t, [], { everything: true }), { go: true, contract: false });
  assert.throws(() => computeRun({ always: [], jobs: { c: { tier: "fast", paths: ["x"], unless: "nope" } } }, ["x"]), /unless names nope/);
});

test("computeRun: a change reaches only the jobs whose paths it matches; the tiering files reach all", () => {
  const t = { always: ["scripts/ci/tier-paths.json"], jobs: tiers.jobs };
  assert.deepEqual(computeRun(t, ["a/x.go"]), { a: true, b: true, h: false, g: false });
  assert.deepEqual(computeRun(t, ["scripts/ci/tier-paths.json"]), { a: true, b: true, h: true, g: true });
  assert.deepEqual(computeRun(t, [], { everything: true }), { a: true, b: true, h: true, g: true });
});

test("computeRun: a union entry runs exactly when one of its members does", () => {
  const t = { always: ["scripts/ci/tier-paths.json"], jobs: { ...tiers.jobs, u: { tier: "heavy", union: ["h", "g"] } } };
  assert.equal(computeRun(t, ["a/x.go"]).u, false);
  assert.equal(computeRun(t, ["g/x.rs"]).u, true);
  assert.equal(computeRun(t, ["scripts/ci/tier-paths.json"]).u, true);
  assert.throws(() => computeRun({ always: [], jobs: { u: { tier: "heavy", union: ["nope"] } } }, []), /union names nope/);
});

test("the real tier file: ci-build-once runs for a Rust-only change, a chart change and a stack change, not for docs", () => {
  const real = JSON.parse(fs.readFileSync(TIERS_FILE, "utf8"));
  assert.equal(computeRun(real, ["services/elitea-vector/src/main.rs"])["ci-build-once"], true);
  assert.equal(computeRun(real, ["libs/rust/agent-runtime/src/lib.rs"])["ci-build-once"], true);
  assert.equal(computeRun(real, ["deploy/helm/elitea/values.yaml"])["ci-build-once"], true);
  assert.equal(computeRun(real, ["services/elitea-main/cmd/elitea-main/main.go"])["ci-build-once"], true);
  assert.equal(computeRun(real, ["apps/elitea-docs/src/content/docs/index.mdx"])["ci-build-once"], false);
});

test("the real tier file: a docs-only change reaches the docs job and not the Rust chains", () => {
  const real = JSON.parse(fs.readFileSync(TIERS_FILE, "utf8"));
  const out = computeRun(real, ["apps/elitea-docs/src/content/docs/index.mdx"]);
  assert.equal(out["ci-docs"], true);
  assert.equal(out["ci-rust"], false);
  assert.equal(out["no-binaries"], true);
});

test("changed-paths: a pull request is diffed against its base, any other event is always true", async () => {
  const { main } = await import("./changed-paths.mjs");
  const out = fs.mkdtempSync(path.join(os.tmpdir(), "cp-"));
  const outFile = path.join(out, "o");
  const run = (cmd, args) => ({ status: 0, stdout: args.some((a) => a === "origin/main...HEAD") ? "services/elitea-main/go.mod\nREADME.md\n" : "" });
  const quiet = () => {};
  const env = { GITHUB_EVENT_NAME: "pull_request", BASE_REF: "main", GITHUB_OUTPUT: outFile };
  assert.equal(main(["go", "**/go.mod", "go.work"], env, run, quiet, quiet), 0);
  assert.equal(main(["rust", "**/Cargo.lock"], env, run, quiet, quiet), 0);
  assert.equal(main(["all", "x"], { GITHUB_EVENT_NAME: "schedule", GITHUB_OUTPUT: outFile }, run, quiet, quiet), 0);
  assert.equal(fs.readFileSync(outFile, "utf8"), "go=true\nrust=false\nall=true\n");
  assert.equal(main([], env, run, quiet, quiet), 2);
});

test("ready_for_review reuses a green fast tier of the same head, and ci-gate accepts the skipped fast jobs", async () => {
  const jobsOf = { 1: [{ name: "fast-gate", conclusion: "failure" }], 2: [{ name: "fast-gate", conclusion: "success" }] };
  const fetchImpl = async (url) => ({
    ok: true,
    json: async () => (url.includes("/workflows/ci.yml/runs") ? { workflow_runs: [{ id: 9, status: "completed" }, { id: 1, status: "completed" }, { id: 3, status: "in_progress" }, { id: 2, status: "completed" }] } : { jobs: jobsOf[Number(url.match(/runs\/(\d+)\/jobs/)[1])] ?? [] }),
  });
  assert.equal(await fastTierAlreadyPassed({ token: "t", repo: "o/r", headSha: "abc", runId: 9 }, fetchImpl), 2);
  const none = async (url) => ({ ok: true, json: async () => (url.includes("/workflows/") ? { workflow_runs: [{ id: 1, status: "completed" }] } : { jobs: jobsOf[1] }) });
  assert.equal(await fastTierAlreadyPassed({ token: "t", repo: "o/r", headSha: "abc", runId: 9 }, none), null);
  // A 128-job run: fast-gate on the fifth page of 30, and one 502 on the way (a page of 100 timed out with 502).
  const big = [...Array.from({ length: 127 }, (_, i) => ({ name: `job ${i}`, conclusion: "success" })), { name: "fast-gate", conclusion: "success" }];
  let hiccup = true;
  const paged = async (url) => {
    if (url.includes("/workflows/")) return { ok: true, json: async () => ({ workflow_runs: [{ id: 4, status: "completed" }] }) };
    if (hiccup) return ((hiccup = false), { ok: false, status: 502 });
    const per = Number(url.match(/per_page=(\d+)/)[1]);
    const page = Number(url.match(/&page=(\d+)/)[1]);
    return { ok: true, json: async () => ({ jobs: big.slice((page - 1) * per, page * per) }) };
  };
  assert.equal(await fastTierAlreadyPassed({ token: "t", repo: "o/r", headSha: "abc", runId: 9 }, paged, async () => {}), 4);
  const reused = withFastReused({ a: true, b: true, h: true, g: false }, tiers);
  assert.deepEqual(reused, { a: false, b: false, h: true, g: false });
  const n = needs({ a: { result: "skipped" }, b: { result: "skipped" } });
  assert.deepEqual(evaluate({ stage: "final", needs: n, run: reused, draft: false, tiers }), { ok: true, problems: [], noRunner: [], notRun: [], notices: [] });
});

test("ci-web-e2e skipped because the lane filter reached no lane is a verdict, not an absence", () => {
  const t = { jobs: { "ci-build-once": { tier: "heavy", paths: ["deploy/**"] }, "ci-web-e2e": { tier: "heavy", paths: ["deploy/**"] } } };
  const r = { "ci-build-once": true, "ci-web-e2e": true };
  const none = { "reaches-stack": "false", "reaches-model": "false", "reaches-handoff": "false", "reaches-sandbox": "false" };
  const base = (build, e2e = { result: "skipped" }) => ({ changes: { result: "success" }, "fast-gate": { result: "success" }, "ci-build-once": build, "ci-web-e2e": e2e });
  // A chart-only pull request: build-once ran and reached no lane.
  assert.deepEqual(evaluate({ stage: "final", needs: base({ result: "success", outputs: none }), run: r, draft: false, tiers: t }), { ok: true, problems: [], noRunner: [], notRun: [], notices: [] });
  // Any lane reached, an output missing, or build-once not a success: still missing.
  for (const build of [
    { result: "success", outputs: { ...none, "reaches-stack": "true" } },
    { result: "success", outputs: { ...none, "reaches-sandbox": "true" } },
    { result: "success", outputs: { "reaches-stack": "false" } },
    { result: "success" },
    { result: "skipped", outputs: none },
  ]) {
    const out = evaluate({ stage: "final", needs: base(build), run: r, draft: false, tiers: t });
    assert.equal(out.ok, false, JSON.stringify(build));
    assert.match(out.problems.join("\n"), /ci-web-e2e: missing/);
  }
  // A failed ci-web-e2e is never excused.
  const failed = evaluate({ stage: "final", needs: base({ result: "success", outputs: none }, { result: "failure" }), run: r, draft: false, tiers: t });
  assert.match(failed.problems.join("\n"), /ci-web-e2e: failure/);
});
