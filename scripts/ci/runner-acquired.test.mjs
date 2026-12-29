// runner-acquired.mjs: what counts as "never acquired", and the verdict on a called workflow.

import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { test } from "node:test";

import { loadYaml } from "./ci-compat.mjs";
import { JOBS_PER_PAGE, RETRY_DELAYS_MS, SECOND_SUFFIX, findJob, listJobs, judgeCalledWorkflow, judgeCalledWorkflows, main, neverAcquired, probe, wantsMacOrWindows } from "./runner-acquired.mjs";

const NAME = "Host (fmt, clippy, tests) + desktop web build";
// The shape of job 138021821938 (PR #2980, run 45264812475), as the API returned it.
const notAcquiredJob = { id: 138021821938, name: `ci-desktop / ${NAME}`, status: "completed", conclusion: "cancelled", runner_name: "", steps: [] };
const notAcquiredNotes = [
  { annotation_level: "failure", message: "The job was not acquired by Runner of type hosted even after multiple attempts" },
  { annotation_level: "notice", message: "Due to capacity constraints, jobs targeting macOS arm64 runners may experience longer queue times." },
];

test("never acquired: completed, not a success, no runner, no step, and GitHub's annotation", () => {
  assert.equal(neverAcquired(notAcquiredJob, notAcquiredNotes), true);
  assert.equal(neverAcquired({ ...notAcquiredJob, runner_name: null }, notAcquiredNotes), true);
});

test("anything else is not: a job that ran, a newer push's cancel, a timeout, a success", () => {
  // Ran and failed: it had a runner and steps.
  assert.equal(neverAcquired({ ...notAcquiredJob, conclusion: "failure", runner_name: "GitHub Actions 1000184474", steps: [{}] }, []), false);
  // Cancelled while queued by a newer push: no runner, no step, but another message.
  assert.equal(neverAcquired(notAcquiredJob, [{ message: "Canceling since a higher priority waiting request for ci-2947 exists" }]), false);
  assert.equal(neverAcquired(notAcquiredJob, []), false);
  // Timed out: it ran.
  assert.equal(neverAcquired({ ...notAcquiredJob, runner_name: "GitHub Actions 1", steps: [{}, {}] }, notAcquiredNotes), false);
  assert.equal(neverAcquired({ ...notAcquiredJob, steps: [{}] }, notAcquiredNotes), false);
  assert.equal(neverAcquired({ ...notAcquiredJob, conclusion: "success" }, notAcquiredNotes), false);
  assert.equal(neverAcquired({ ...notAcquiredJob, status: "in_progress" }, notAcquiredNotes), false);
  assert.equal(neverAcquired(undefined, notAcquiredNotes), false);
});

test("findJob: the one job by name, with or without the caller's prefix; none or two is an error", () => {
  assert.equal(findJob([{ name: "x" }, notAcquiredJob], NAME), notAcquiredJob);
  assert.equal(findJob([{ name: NAME, id: 1 }], NAME).id, 1);
  assert.throws(() => findJob([{ name: "x" }], NAME), /found 0/);
  assert.throws(() => findJob([notAcquiredJob, { ...notAcquiredJob, id: 2 }], NAME), /found 2/);
  // A second-attempt job's longer name is not the first attempt's.
  assert.equal(findJob([notAcquiredJob, { name: `ci-desktop / ${NAME} — second attempt (the first got no runner)` }], NAME), notAcquiredJob);
});

const fakeApi = (jobs, annotations, seen = []) => async (url) => {
  seen.push(url);
  if (url.includes("/actions/runs/")) return { ok: true, json: async () => ({ jobs }) };
  if (url.includes("/check-runs/")) return { ok: true, json: async () => annotations };
  return { ok: false, status: 404 };
};
const env = { GITHUB_TOKEN: "t", GITHUB_REPOSITORY: "o/r", GITHUB_RUN_ID: "45264812475", GITHUB_RUN_ATTEMPT: "1", JOB_NAME: NAME };

test("probe reads this run attempt's jobs and the job's annotations", async () => {
  const seen = [];
  assert.equal(await probe(env, fakeApi([notAcquiredJob], notAcquiredNotes, seen), () => {}), true);
  assert.match(seen[0], /\/repos\/o\/r\/actions\/runs\/45264812475\/attempts\/1\/jobs/);
  assert.match(seen[1], /\/repos\/o\/r\/check-runs\/138021821938\/annotations/);
  assert.equal(await probe(env, fakeApi([{ ...notAcquiredJob, runner_name: "r", steps: [{}] }], []), () => {}), false);
});

test("probe fails loudly: a missing variable or an API error is an error, not `false`", async () => {
  await assert.rejects(probe({ ...env, JOB_NAME: "" }, fakeApi([], []), () => {}), /JOB_NAME/);
  await assert.rejects(probe(env, async () => ({ ok: false, status: 403 }), () => {}, noWait), /HTTP 403/);
});

const noWait = async () => {};

test("a 5xx, a 429 or a network error is asked again; the answer after it counts (PR #4014's probe gave up on one 502)", async () => {
  for (const hiccup of [{ ok: false, status: 502 }, { ok: false, status: 503 }, { ok: false, status: 429 }, new Error("socket hang up")]) {
    const seen = [];
    const waits = [];
    let calls = 0;
    const api = fakeApi([notAcquiredJob], notAcquiredNotes, seen);
    const flaky = async (url, init) => (calls++ === 0 ? (hiccup instanceof Error ? Promise.reject(hiccup) : hiccup) : api(url, init));
    assert.equal(await probe(env, flaky, () => {}, async (ms) => waits.push(ms)), true, String(hiccup.status ?? hiccup.message));
    assert.deepEqual(waits, [RETRY_DELAYS_MS[0]]);
  }
});

test("a 4xx other than 429 is an answer and is not asked again", async () => {
  let calls = 0;
  const waits = [];
  await assert.rejects(probe(env, async () => (calls++, { ok: false, status: 404 }), () => {}, async (ms) => waits.push(ms)), /HTTP 404/);
  assert.equal(calls, 1);
  assert.deepEqual(waits, []);
});

test("a GET that keeps failing gives up after the last retry, with the last status", async () => {
  let calls = 0;
  const waits = [];
  await assert.rejects(probe(env, async () => (calls++, { ok: false, status: 502 }), () => {}, async (ms) => waits.push(ms)), /HTTP 502/);
  assert.equal(calls, RETRY_DELAYS_MS.length + 1);
  assert.deepEqual(waits, RETRY_DELAYS_MS);
});

// Run 49859250761 (PR #3928, #3979): both macOS jobs never acquired, the probe and
// the second attempt skipped. The API's shapes; the expression context read the
// two calling jobs as `abandoned`.
const LT = "Local tools — tests on macOS, Seatbelt enforced";
const run3979 = [
  { id: 153654839279, name: `ci-desktop / ${NAME}`, status: "completed", conclusion: "cancelled", runner_name: "", steps: [] },
  { id: 153654839329, name: "ci-desktop / Host + local tools — windows-latest (clippy, tests)", status: "completed", conclusion: "success", runner_name: "GitHub Actions 1000211982", steps: [{}] },
  { id: 153654839471, name: "ci-desktop / Browser pane drivers — ubuntu-latest (clippy, tests, real engine)", status: "completed", conclusion: "success", runner_name: "GitHub Actions 1000211979", steps: [{}] },
  { id: 153665892026, name: "ci-desktop / Was the macOS host job ever given a runner?", status: "completed", conclusion: "skipped", runner_name: "", steps: [] },
  { id: 153665894387, name: `ci-desktop / ${NAME}${SECOND_SUFFIX}`, status: "completed", conclusion: "skipped", runner_name: "", steps: [] },
  { id: 153680870230, name: "ci-desktop / Desktop verdict", status: "completed", conclusion: "success", runner_name: "eng-runner-runner-wt4hh", steps: [{}] },
  { id: 153654839185, name: `ci-local-tools-macos / ${LT}`, status: "completed", conclusion: "cancelled", runner_name: "", steps: [] },
  { id: 1, name: "ci-web / Build (four entries + bundle budget + bundle secrets)", status: "completed", conclusion: "success", runner_name: "eng-runner-runner-4fbvg", steps: [{}] },
];
const notes3979 = { 153654839279: notAcquiredNotes, 153654839185: notAcquiredNotes };
const replace = (jobs, name, over) => jobs.map((j) => (j.name === name ? { ...j, ...over } : j));

test("judge: run 49859250761 as it was — never acquired, probe skipped, second attempt skipped — is a failure (the probe should have run)", () => {
  const v = judgeCalledWorkflow("ci-desktop", run3979, notes3979);
  assert.equal(v.verdict, "fail");
  assert.match(v.why.join("\n"), /second attempt was skipped/);
});

test("judge: ci-local-tools-macos as it was then (no second attempt at all) is no-runner, not a failure", () => {
  const v = judgeCalledWorkflow("ci-local-tools-macos", run3979, notes3979);
  assert.equal(v.verdict, "no-runner");
  assert.match(v.why.join("\n"), /never acquired by a runner, and it has no second attempt/);
});

test("judge: never acquired, second attempt ran and passed: pass", () => {
  const jobs = replace(run3979, `ci-desktop / ${NAME}${SECOND_SUFFIX}`, { conclusion: "success", runner_name: "GitHub Actions 2", steps: [{}] });
  const v = judgeCalledWorkflow("ci-desktop", jobs, notes3979);
  assert.equal(v.verdict, "pass");
  assert.match(v.why.join("\n"), /second attempt ran and passed/);
});

test("judge: never acquired twice is no-runner; a second attempt that ran and failed is fail", () => {
  const twice = replace(run3979, `ci-desktop / ${NAME}${SECOND_SUFFIX}`, { id: 9, conclusion: "cancelled" });
  assert.equal(judgeCalledWorkflow("ci-desktop", twice, { ...notes3979, 9: notAcquiredNotes }).verdict, "no-runner");
  // The same shape without GitHub's annotation (cancelled by a newer push) is not capacity.
  assert.equal(judgeCalledWorkflow("ci-desktop", twice, notes3979).verdict, "fail");
  const failed = replace(run3979, `ci-desktop / ${NAME}${SECOND_SUFFIX}`, { id: 9, conclusion: "failure", runner_name: "GitHub Actions 3", steps: [{}] });
  assert.equal(judgeCalledWorkflow("ci-desktop", failed, { ...notes3979, 9: notAcquiredNotes }).verdict, "fail");
});

test("judge: a macOS or Windows job with no machine is not-run; with any other such job it is no-runner", () => {
  const on = (jobs, labels) => jobs.map((j) => ({ ...j, labels }));
  const twice = replace(run3979, `ci-desktop / ${NAME}${SECOND_SUFFIX}`, { id: 9, conclusion: "cancelled" });
  const notes = { ...notes3979, 9: notAcquiredNotes };
  assert.equal(judgeCalledWorkflow("ci-desktop", on(twice, ["macos-latest"]), notes).verdict, "not-run");
  assert.equal(judgeCalledWorkflow("ci-local-tools-macos", on(run3979, ["windows-latest"]), notes3979).verdict, "not-run");
  assert.equal(judgeCalledWorkflow("ci-desktop", on(twice, ["ubuntu-latest"]), notes).verdict, "no-runner");
  // A macOS job that ran and failed is a failure, whatever its labels.
  const failed = replace(twice, `ci-desktop / ${NAME}${SECOND_SUFFIX}`, { conclusion: "failure", runner_name: "r", steps: [{}] });
  assert.equal(judgeCalledWorkflow("ci-desktop", on(failed, ["macos-latest"]), notes).verdict, "fail");
  assert.equal(wantsMacOrWindows({}), false);
  assert.equal(wantsMacOrWindows({ labels: ["macos-latest"] }), true);
});

test("judge: a job that ran and failed stays a failure, whatever else was never acquired", () => {
  const ranAndFailed = replace(run3979, `ci-desktop / ${NAME}`, { conclusion: "failure", runner_name: "GitHub Actions 4", steps: [{}, {}] });
  assert.equal(judgeCalledWorkflow("ci-desktop", ranAndFailed, notes3979).verdict, "fail");
  const otherFailed = replace(
    replace(run3979, `ci-desktop / ${NAME}${SECOND_SUFFIX}`, { conclusion: "success", runner_name: "r", steps: [{}] }),
    "ci-desktop / Host + local tools — windows-latest (clippy, tests)",
    { conclusion: "failure" },
  );
  assert.equal(judgeCalledWorkflow("ci-desktop", otherFailed, notes3979).verdict, "fail");
  // A failure and a no-runner together: fail (red), never grey.
  const both = replace(run3979, "ci-desktop / Host + local tools — windows-latest (clippy, tests)", { conclusion: "failure" });
  assert.equal(judgeCalledWorkflow("ci-local-tools-macos", both, notes3979).verdict, "no-runner");
  const mixed = [...both, { id: 7, name: `ci-local-tools-macos / other`, status: "completed", conclusion: "failure", runner_name: "r", steps: [{}] }];
  assert.equal(judgeCalledWorkflow("ci-local-tools-macos", mixed, notes3979).verdict, "fail");
  // The workflow did not pass, yet every job reads success or skipped (a self-cancel, a
  // run cancelled with the rest recorded skipped): no positive evidence, so fail, never pass.
  const unexplained = run3979.filter((j) => !j.name.startsWith(`ci-desktop / ${NAME}`) || j.name.endsWith(SECOND_SUFFIX));
  const v = judgeCalledWorkflow("ci-desktop", unexplained, notes3979);
  assert.equal(v.verdict, "fail");
  assert.match(v.why.join("\n"), /did not pass, but no job of it failed or was retried/);
  // No job of the workflow in the run: nothing to judge, so fail.
  assert.equal(judgeCalledWorkflow("ci-nothing", run3979, notes3979).verdict, "fail");
});

test("judgeCalledWorkflows reads the run's latest jobs and only the annotations of jobs with no runner and no step", async () => {
  const seen = [];
  const out = await judgeCalledWorkflows(["ci-desktop", "ci-local-tools-macos"], env, async (url) => {
    seen.push(url);
    if (url.includes("/actions/runs/")) return { ok: true, json: async () => ({ jobs: run3979 }) };
    if (url.includes("/check-runs/")) return { ok: true, json: async () => notAcquiredNotes };
    return { ok: false, status: 404 };
  });
  assert.match(seen[0], /\/actions\/runs\/45264812475\/jobs\?filter=latest&per_page=30&page=1$/);
  assert.deepEqual(seen.slice(1).map((u) => u.match(/check-runs\/(\d+)/)[1]).sort(), ["153654839185", "153654839279"]);
  assert.equal(out["ci-desktop"].verdict, "fail");
  assert.equal(out["ci-local-tools-macos"].verdict, "no-runner");
  await assert.rejects(judgeCalledWorkflows(["ci-desktop"], env, async () => ({ ok: false, status: 502 }), noWait), /HTTP 502/);
});

const here = path.dirname(new URL(import.meta.url).pathname);
const workflow = (file) => loadYaml(fs.readFileSync(path.join(here, "..", "..", ".github", "workflows", file), "utf8"));
// [workflow, first attempt, probe, second attempt]: one shape for every macOS job with a second attempt.
const RETRIED = [
  ["ci-desktop.yml", "desktop", "host-runner", "desktop-second-attempt"],
  ["ci-local-tools-macos.yml", "seatbelt", "seatbelt-runner", "seatbelt-second-attempt"],
];

for (const [file, first, probeId, second] of RETRIED) {
  test(`${file} is wired to this script: the probe's if, the probed name, the second attempt's name and if`, () => {
    const jobs = workflow(file).jobs;
    // #3979: a never-acquired job's result reads `abandoned`. An if that lists failure words
    // (`== 'failure' || == 'cancelled'`) skips the probe; only "did not pass" is allowed.
    assert.equal(jobs[probeId].if, `\${{ always() && needs.${first}.result != 'success' && needs.${first}.result != 'skipped' }}`);
    assert.deepEqual([].concat(jobs[probeId].needs), [first]);
    // A renamed first attempt would make the probe throw, and the second attempt would never start.
    const probeStep = jobs[probeId].steps.find((s) => s.id === "probe");
    assert.match(probeStep.run, /runner-acquired\.mjs probe/);
    assert.equal(probeStep.env.JOB_NAME, jobs[first].name);
    assert.deepEqual(jobs[probeId].permissions, { contents: "read", actions: "read", checks: "read" });
    // ci-gate finds the second attempt by name.
    assert.equal(jobs[second].name, jobs[first].name + SECOND_SUFFIX);
    assert.deepEqual([].concat(jobs[second].needs), [probeId]);
    assert.equal(jobs[second].if, `\${{ always() && needs.${probeId}.outputs.not-acquired == 'true' }}`);
    assert.equal(jobs[second]["runs-on"], jobs[first]["runs-on"]);
    // The same steps: both attempts use the same local action.
    const action = (id) => jobs[id].steps.map((s) => s.uses).filter((u) => String(u).startsWith("./.github/actions/"));
    assert.deepEqual(action(second), action(first));
    assert.equal(action(first).length, 1);
    // A second attempt never writes the cache key the first one owns.
    for (const s of jobs[second].steps) if (String(s.uses).startsWith("Swatinem/rust-cache")) assert.equal(s.with["save-if"], false);
  });
}

test("ci.yml: the callers of the retried workflows can read jobs and annotations, and both gates pass a token", () => {
  const ci = workflow("ci.yml").jobs;
  for (const id of ["ci-desktop", "ci-local-tools-macos"]) {
    assert.equal(ci[id].permissions?.actions, "read", id);
    assert.equal(ci[id].permissions?.checks, "read", id);
  }
  for (const id of ["fast-gate", "ci-gate"]) {
    assert.equal(ci[id].permissions?.checks, "read", id);
    assert.equal(ci[id].permissions?.actions, "write", id);
    const step = ci[id].steps.find((s) => /scripts\/ci\/ci-gate\.mjs/.test(String(s.run ?? "")));
    assert.equal(step.env.GITHUB_TOKEN, "${{ github.token }}", id);
  }
});

test("main writes the probe's output line", async () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "runner-acquired-"));
  const out = path.join(dir, "out");
  fs.writeFileSync(out, "");
  await main(["node", "x", "probe"], { ...env, GITHUB_OUTPUT: out }, () => {}, fakeApi([notAcquiredJob], notAcquiredNotes));
  assert.equal(fs.readFileSync(out, "utf8"), "not-acquired=true\n");
  await assert.rejects(main(["node", "x", "verdict"], {}, () => {}), /usage/);
});

test("jobs are listed 30 to a page, every page until a short one (a page of 100 timed out with 502 on a 128-job run)", async () => {
  const all = Array.from({ length: 128 }, (_, i) => ({ id: i, name: `job ${i}` }));
  const asked = [];
  const get = async (url) => {
    asked.push(url);
    const per = Number(url.match(/per_page=(\d+)/)[1]);
    const page = Number(url.match(/&page=(\d+)/)[1]);
    return { jobs: all.slice((page - 1) * per, page * per) };
  };
  const jobs = await listJobs(get, "actions/runs/1/attempts/3/jobs");
  assert.equal(JOBS_PER_PAGE, 30);
  assert.equal(jobs.length, 128);
  assert.equal(asked.length, 5);
  assert.ok(asked.every((u) => u.includes("per_page=30")));
});
