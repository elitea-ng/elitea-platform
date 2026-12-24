import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

import {
  CASES,
  KIND_IMAGE_TAGS,
  RELEASES,
  Report,
  WINDOW_STEPS,
  gitTag,
  imageTag,
  inOrder,
  killPlan,
  logHas,
  matrix,
  parseArgs,
  parseJsonLog,
  parseWindowTable,
  podExitCode,
  randomGuid,
  redact,
  retagValues,
  sameAnswer,
  stepsStarted,
  waitUntil,
} from "./guid-upgrade-lib.mjs";

const REPO = fileURLToPath(new URL("../../", import.meta.url));

test("a pull request runs the three cases from 8.1.0, the plain upgrade from 8.0.0, and one compose leg", () => {
  const m = matrix("pull_request");
  assert.deepEqual(
    m.kind.map((l) => `${l.from}/${l.case}`),
    ["8.1.0/upgrade", "8.1.0/failing-check", "8.1.0/killed-job", "8.0.0/upgrade"],
  );
  assert.deepEqual(m.compose.map((l) => `${l.from}/${l.case}`), ["8.1.0/upgrade"]);
  for (const leg of [...m.kind, ...m.compose]) {
    assert.ok(leg.name.startsWith(`${leg.platform}: `), leg.name);
    assert.ok(CASES.includes(leg.case));
    assert.ok(leg.from in RELEASES, `${leg.from} is not a known release`);
  }
});

test("the weekly run and a dispatch add the nightly of 8.2 and the compose leg from 8.0.0", () => {
  for (const event of ["schedule", "workflow_dispatch"]) {
    const m = matrix(event);
    assert.ok(m.kind.some((l) => l.from.startsWith("8.2.0-nightly")), event);
    assert.ok(m.compose.some((l) => l.from === "8.0.0"), event);
    assert.ok(m.kind.length > matrix("pull_request").kind.length);
  }
});

test("every release of the matrix is a tag of this repository's naming", () => {
  for (const version of Object.keys(RELEASES)) {
    assert.equal(gitTag(version), `v${version}`);
    assert.equal(imageTag(version), version);
  }
});

test("only the killed-job case kills the pod, in two phases of the window", () => {
  assert.deepEqual(killPlan("upgrade"), []);
  assert.deepEqual(killPlan("failing-check"), []);
  const plan = killPlan("killed-job");
  assert.equal(plan.length, 2);
  for (const k of plan) assert.ok(WINDOW_STEPS.includes(k.at), k.at);
  assert.ok(WINDOW_STEPS.indexOf(plan[0].at) < WINDOW_STEPS.indexOf(plan[1].at));
});

test("WINDOW_STEPS are the steps the program starts, in its order", () => {
  const steps = readFileSync(`${REPO}services/elitea-main/internal/upgrade/steps.go`, "utf8");
  const names = [...steps.matchAll(/\{phase: Phase\w+, name: "([a-z0-9-]+)"/g)].map((m) => m[1]);
  assert.deepEqual(WINDOW_STEPS, names);
});

test("the log is read line by line, JSON or not", () => {
  const text = [
    '{"level":"INFO","msg":"step starts","step":"copy","run":"r1"}',
    "not json at all",
    "",
    '{"msg":"step starts","step":"work"}',
    '{"msg":"step starts","step":"copy"}',
    '{"msg":"the copy is complete","seconds":3}',
  ].join("\n");
  const lines = parseJsonLog(text);
  assert.equal(lines.length, 5);
  assert.equal(lines[1].raw, true);
  assert.deepEqual(stepsStarted(lines), ["copy", "work"]);
  assert.ok(logHas(lines, "the copy is complete"));
  assert.ok(!logHas(lines, "the platform is held"));
});

test("inOrder finds a subsequence and nothing else", () => {
  assert.ok(inOrder(["a", "x", "b", "c"], ["a", "b", "c"]));
  assert.ok(!inOrder(["b", "a"], ["a", "b"]));
  assert.ok(!inOrder([], ["a"]));
  assert.ok(inOrder(["a"], []));
});

// The same format as internal/upgrade/window.go: "%-34s %12s %7s %s".
function goRow(label, time, share, outcome) {
  return `${label.padEnd(34)} ${time.padStart(12)} ${share.padStart(7)} ${outcome}`;
}

test("the window table is read as the Go code prints it", () => {
  const text = [
    "some log line before",
    "Window table of run run-7",
    goRow("step", "time", "share", "outcome"),
    goRow("B2 fence, wave one", "12s", "3%", "ok"),
    goRow("B6 stored files and vectors", "1m30s", "40%", "ok"),
    goRow("B10 open", "5s", "", "not finished"),
    `${"steps of the window together".padEnd(34)} ${"4m10s".padStart(12)}`,
    `${"from the first stop to the end".padEnd(34)} ${"4m40s".padStart(12)}`,
  ].join("\n");
  const t = parseWindowTable(text);
  assert.equal(t.run, "run-7");
  assert.deepEqual(
    t.rows.map((r) => [r.label, r.time, r.share, r.outcome]),
    [
      ["B2 fence, wave one", "12s", "3%", "ok"],
      ["B6 stored files and vectors", "1m30s", "40%", "ok"],
      ["B10 open", "5s", "", "not finished"],
    ],
  );
  assert.equal(t.totals["steps of the window together"], "4m10s");
  assert.equal(t.totals["from the first stop to the end"], "4m40s");
  assert.deepEqual(parseWindowTable("nothing here").rows, []);
});

test("the exit code of the upgrade container is read from the pod, also after a restart", () => {
  const pod = (state, lastState) => ({ status: { containerStatuses: [{ name: "other", state: { terminated: { exitCode: 9 } } }, { name: "elitea-upgrade", state, lastState }] } });
  assert.equal(podExitCode(pod({ terminated: { exitCode: 6 } })), 6);
  assert.equal(podExitCode(pod({ running: {} }, { terminated: { exitCode: 137 } })), 137);
  assert.equal(podExitCode(pod({ running: {} })), null);
  assert.equal(podExitCode({}), null);
});

test("the values file keeps the number of images it was written for", () => {
  const text = "main:\n  image:\n    tag: kind\n    pullPolicy: IfNotPresent\nother:\n  tag: kind\n  tag: v1\n";
  assert.equal(retagValues(text, "kind-guid", 2), text.replace(/tag: kind$/gm, "tag: kind-guid"));
  assert.throws(() => retagValues(text, "kind-guid", 3), /expects 3/);
});

test("the real values file of the kind stack has the images this script retags", () => {
  const values = readFileSync(`${REPO}deploy/kind/values-kind.yaml`, "utf8");
  const count = (values.match(/^\s*tag:\s*kind\s*$/gm) ?? []).length;
  assert.equal(count, KIND_IMAGE_TAGS, "the kind stack's image list changed: update KIND_IMAGE_TAGS and the images the workflow retags");
  assert.equal(retagValues(values, "kind-guid", KIND_IMAGE_TAGS).includes("tag: kind-guid"), true);
});

test("two answers are the same answer when only the ids differ", () => {
  const a = { status: 404, body: '{"error":"not found","id":"11111111-2222-4333-a444-555555555555"}' };
  const b = { status: 404, body: '{"error":"not found","id":"aaaaaaaa-bbbb-4ccc-addd-eeeeeeeeeeee"}' };
  const c = { status: 404, body: '{"error":"project 1 not found"}' };
  const d = { status: 404, body: '{"error":"project 7 not found"}' };
  assert.ok(sameAnswer(a, b));
  assert.ok(sameAnswer(c, d));
  assert.ok(!sameAnswer(a, { status: 403, body: a.body }));
  assert.ok(!sameAnswer(a, { status: 404, body: '{"error":"forbidden"}' }));
  assert.match(randomGuid(), /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-a[0-9a-f]{3}-[0-9a-f]{12}$/);
});

test("the password of a DSN never reaches a line", () => {
  assert.equal(redact("connect postgres://elitea:s3cret@db:5432/x failed"), "connect postgres://elitea:***@db:5432/x failed");
  assert.equal(redact("postgresql://u:p%40ss@h/d"), "postgresql://u:***@h/d");
  assert.equal(redact("no secret here"), "no secret here");
});

test("the report counts a skipped check and names it, so that it cannot read as passed", () => {
  const quiet = console.log;
  const quietErr = console.error;
  console.log = () => {};
  console.error = () => {};
  try {
    const r = new Report("leg");
    r.pass("a");
    r.check("b", false, "why");
    r.skip("c", "the server story is not in this build");
    assert.equal(r.failed.length, 1);
    assert.equal(r.skipped.length, 1);
    const md = r.markdown();
    assert.match(md, /1 passed, 1 failed, 1 not run/);
    assert.match(md, /\*\*Not run:\*\* c \(the server story is not in this build\)/);
  } finally {
    console.log = quiet;
    console.error = quietErr;
  }
});

test("waitUntil returns the value, and fails with what it waited for", async () => {
  let n = 0;
  assert.equal(await waitUntil(() => (++n >= 3 ? "done" : null), { everyMs: 1, timeoutMs: 1000 }), "done");
  await assert.rejects(waitUntil(() => null, { everyMs: 1, timeoutMs: 20, what: "the pod" }), /timed out waiting for the pod/);
});

test("arguments are read in both spellings", () => {
  assert.deepEqual(parseArgs(["word", "--from", "8.1.0", "--case=upgrade", "--keep"]), { _: ["word"], from: "8.1.0", case: "upgrade", keep: "true" });
});

test("the matrix script writes both legs lists as JSON that the workflow reads with fromJSON", () => {
  for (const event of ["pull_request", "schedule"]) {
    const res = spawnSync("node", [`${REPO}scripts/ci/guid-upgrade-matrix.mjs`, event], { encoding: "utf8", env: { ...process.env, GITHUB_OUTPUT: "" } });
    assert.equal(res.status, 0, res.stderr);
    const out = Object.fromEntries(res.stdout.trim().split("\n").map((l) => [l.slice(0, l.indexOf("=")), JSON.parse(l.slice(l.indexOf("=") + 1))]));
    assert.deepEqual(out.kind, matrix(event).kind);
    assert.deepEqual(out.compose, matrix(event).compose);
  }
});

test("the workflow reads its matrices from the plan job and names the scripts that exist", () => {
  const wf = readFileSync(`${REPO}.github/workflows/ci-guid-upgrade.yml`, "utf8");
  assert.match(wf, /include: \$\{\{ fromJSON\(needs\.plan\.outputs\.kind\) \}\}/);
  assert.match(wf, /include: \$\{\{ fromJSON\(needs\.plan\.outputs\.compose\) \}\}/);
  for (const script of ["guid-upgrade-kind.mjs", "guid-upgrade-compose.mjs", "guid-upgrade-matrix.mjs", "guid-upgrade-lib.test.mjs"]) {
    assert.ok(wf.includes(`scripts/ci/${script}`), script);
    readFileSync(`${REPO}scripts/ci/${script}`, "utf8");
  }
  // The job-level `if` has no matrix context: no leg may be skipped that way.
  assert.ok(!/if: \$\{\{[^}]*matrix\./.test(wf.split("steps:")[0]));
  assert.ok(!wf.includes("pull_request:"), "a called workflow has no pull_request arm of its own");
});
