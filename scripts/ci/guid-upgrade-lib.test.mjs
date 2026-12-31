import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

import {
  CASES,
  GENERATED_PATHS,
  KIND_IMAGE_TAGS,
  RELEASES,
  Report,
  WINDOW_STEPS,
  carryOverGenerated,
  chooseChart,
  gitTag,
  imageTag,
  inOrder,
  killPlan,
  logHas,
  matrix,
  parseArgs,
  parseJsonLog,
  parseWindowTable,
  windowTableProblems,
  podExitCode,
  randomGuid,
  redact,
  retagValues,
  sameAnswer,
  stepsStarted,
  waitUntil,
} from "./guid-upgrade-lib.mjs";

const REPO = fileURLToPath(new URL("../../", import.meta.url));

test("a pull request runs the three cases from 8.1.0, the plain upgrade from 8.0.0 and from 9.0.1, and one compose leg", () => {
  const m = matrix("pull_request");
  assert.deepEqual(
    m.kind.map((l) => `${l.from}/${l.case}`),
    ["8.1.0/upgrade", "8.1.0/failing-check", "8.1.0/killed-job", "8.0.0/upgrade", "9.0.1/upgrade"],
  );
  assert.deepEqual(m.compose.map((l) => `${l.from}/${l.case}`), ["8.1.0/upgrade"]);
  for (const leg of [...m.kind, ...m.compose]) {
    assert.ok(leg.name.startsWith(`${leg.platform}: `), leg.name);
    assert.ok(CASES.includes(leg.case));
    assert.ok(leg.from in RELEASES, `${leg.from} is not a known release`);
  }
});

test("every kind leg names its script, and only the 9.0.1 leg uses the one for GUID releases", () => {
  for (const event of ["pull_request", "schedule"]) {
    for (const leg of matrix(event).kind) {
      assert.equal(leg.script, leg.from === "9.0.1" ? "upgrade-from-guid-kind.mjs" : "guid-upgrade-kind.mjs", leg.name);
      readFileSync(`${REPO}scripts/ci/${leg.script}`, "utf8");
    }
  }
});

test("the weekly run and a dispatch add 7.11.0 on kind and the compose leg from 8.0.0", () => {
  for (const event of ["schedule", "workflow_dispatch"]) {
    const m = matrix(event);
    assert.ok(m.kind.some((l) => l.from === "7.11.0"), event);
    assert.ok(m.compose.some((l) => l.from === "8.0.0"), event);
    assert.ok(m.kind.length > matrix("pull_request").kind.length);
  }
});

test("no leg starts from a nightly build: the nightlies and their tags are cleaned up, so such a leg breaks the workflow", () => {
  for (const event of ["pull_request", "schedule", "workflow_dispatch"]) {
    for (const leg of [...matrix(event).kind, ...matrix(event).compose]) assert.ok(!/nightly/.test(leg.from), `${event}: ${leg.name}`);
  }
  assert.ok(!Object.keys(RELEASES).some((v) => /nightly/.test(v)));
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
  for (const script of ["guid-upgrade-kind.mjs", "upgrade-from-guid-lib.test.mjs", "guid-upgrade-compose.mjs", "guid-upgrade-matrix.mjs", "guid-upgrade-lib.test.mjs"]) {
    assert.ok(wf.includes(`scripts/ci/${script}`), script);
    readFileSync(`${REPO}scripts/ci/${script}`, "utf8");
  }
  // The job-level `if` has no matrix context: no leg may be skipped that way.
  assert.ok(!/if: \$\{\{[^}]*matrix\./.test(wf.split("steps:")[0]));
  assert.ok(!wf.includes("pull_request:"), "a called workflow has no pull_request arm of its own");
});

test("the files the old deployment generated are carried into the new tree, and the old ones win", () => {
  const root = mkdtempSync(join(tmpdir(), "carry-"));
  try {
    const oldTree = join(root, "old");
    const newTree = join(root, "new");
    mkdirSync(join(oldTree, "deploy/certs/vector"), { recursive: true });
    mkdirSync(join(oldTree, "deploy/.stack-secrets"), { recursive: true });
    writeFileSync(join(oldTree, "deploy/certs/ca.crt"), "old ca");
    writeFileSync(join(oldTree, "deploy/certs/vector/v.crt"), "old vector");
    writeFileSync(join(oldTree, "deploy/.stack-secrets/p.env"), "SECRETS_MASTER_KEY=old");
    mkdirSync(join(newTree, "deploy/certs"), { recursive: true });
    writeFileSync(join(newTree, "deploy/certs/ca.crt"), "leftover of another run");
    writeFileSync(join(newTree, "deploy/certs/stale.crt"), "stale");
    const copied = carryOverGenerated(oldTree, newTree);
    assert.deepEqual(copied, ["deploy/certs", "deploy/.stack-secrets"], "a path the old tree lacks is not an error");
    assert.equal(readFileSync(join(newTree, "deploy/certs/ca.crt"), "utf8"), "old ca");
    assert.equal(readFileSync(join(newTree, "deploy/certs/vector/v.crt"), "utf8"), "old vector");
    assert.equal(readFileSync(join(newTree, "deploy/.stack-secrets/p.env"), "utf8"), "SECRETS_MASTER_KEY=old", "the master key of the old vault comes with it");
    assert.ok(!existsSync(join(newTree, "deploy/certs/stale.crt")), "a leftover is not mixed with the deployment's own files");
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test("every directory of the checkout that the stack generates and git ignores is carried over", () => {
  const ignore = readFileSync(fileURLToPath(new URL("../../.gitignore", import.meta.url)), "utf8").split("\n").map((l) => l.trim());
  for (const rel of GENERATED_PATHS) assert.ok(ignore.includes(`${rel}/`), `${rel} is carried over, but .gitignore does not ignore it: the list names a path nothing generates`);
  // The three the stack writes (standalone-stack.sh): certificates, secrets, the key ring.
  for (const rel of ["deploy/certs", "deploy/.stack-secrets", "deploy/.vault-keyring"]) assert.ok(GENERATED_PATHS.includes(rel), `${rel} is generated by the stack and is not carried over`);
});

test("a leg uploads its reports, logs, diagnostics and values, not the whole output directory with the old tree", () => {
  const text = readFileSync(fileURLToPath(new URL("../../.github/workflows/ci-guid-upgrade.yml", import.meta.url)), "utf8");
  const uploads = text.split("uses: actions/upload-artifact").slice(1);
  assert.equal(uploads.length, 2, "one upload for the kind legs and one for the compose leg");
  for (const u of uploads) {
    const block = u.split("\n      - name:")[0];
    assert.doesNotMatch(block, /path: \$\{\{ env\.GUID_UPGRADE_OUT \}\}\s*\n/, "the path is the whole directory");
    for (const want of ["/report.md", "/diagnostics.txt", "/logs/", "/values-*.yaml"]) assert.ok(block.includes(`GUID_UPGRADE_OUT }}${want}`), `${want} is not uploaded`);
    assert.ok(!block.includes("old-tree"), "the old tree is not evidence");
  }
});

test("an interrupted step counts as finished only after a kill and a later ok", () => {
  const row = (label, outcome) => ({ label, outcome });
  const resumed = [row("copy", "ok"), row("work", "interrupted"), row("work", "ok")];
  assert.deepEqual(windowTableProblems(resumed, { kills: true }), []);
  assert.equal(windowTableProblems(resumed).length, 1);
  assert.equal(windowTableProblems([row("work", "interrupted")], { kills: true }).length, 1);
  assert.equal(windowTableProblems([row("work", "error"), row("work", "ok")], { kills: true }).length, 1);
});

test("chooseChart: the source directory by default, the packed copy on request, nothing else", () => {
  const repo = fileURLToPath(new URL("../../", import.meta.url));
  const out = mkdtempSync(join(tmpdir(), "choose-chart-"));
  try {
    assert.equal(chooseChart(repo, out, "source"), "deploy/helm/elitea");
    const dir = chooseChart(repo, out, "packed");
    assert.equal(dir, join(out, "chart-packed", "elitea"));
    assert.ok(existsSync(join(dir, "Chart.yaml")));
    assert.ok(!/\{\{-? ?\/\*[^*]{40}/.test(readFileSync(join(dir, "templates", "main", "deployment.yaml"), "utf8")), "the packed chart still holds a long template comment");
    assert.throws(() => chooseChart(repo, out, "both"), /use source or packed/);
  } finally {
    rmSync(out, { recursive: true, force: true });
  }
});
