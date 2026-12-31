#!/usr/bin/env node
// The verdicts of ci.yml: `fast-gate` (stage `fast`) and `ci-gate` (`final`).
//
// Both run with `if: always()` and read what their `needs` did, so a job that
// the path filter skipped counts as a success and a job that FAILED or was
// CANCELLED never does. What a skip means depends on why it happened, which is
// why the gate also reads the `changes` output:
//
//   run[job] false      the change does not reach the job: skipped is correct.
//   run[job] true       the job must have succeeded. A fast job that was skipped
//                       anyway, or a heavy job skipped because the fast tier
//                       failed or the pull request is a draft, is MISSING: the
//                       gate names it and fails, so a check list that went green
//                       by absence cannot reach a required check.
//
// A run that a newer one superseded (the ci-<pr> concurrency group cancelled it)
// never reaches this script: ci-gate-superseded.mjs, the step before it, cancels
// that run (grey) when a newer run of the PR exists (#3476). A cancelled filter
// that gets here has no newer run behind it, so it fails, red.
//
// On a draft the ci-gate job does not run at all (ci.yml skips it, grey not red;
// check-tiering.mjs holds that), and fast-gate is the draft's signal. `final`
// still fails if it is ever evaluated for a draft: the heavy tier has not run,
// so a draft has no verdict, and a skipped gate must not become a passing one.

import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

import { cancelOwnRun } from "./ci-gate-superseded.mjs";
import { isEntrypoint } from "./py-compat.mjs";
import { judgeCalledWorkflows } from "./runner-acquired.mjs";

const SELF = fileURLToPath(import.meta.url);
export const TIERS_FILE = path.join(path.dirname(SELF), "tier-paths.json");

// ci-web-e2e's lanes each carry their own lane-filter `if:`
// (scripts/ci/e2e-lane-filter.sh, run by ci-build-once's model-path-changes
// job). A change the path filter sends to ci-web-e2e (deploy/** holds the
// compose files) can still reach no lane: a chart-only pull request. Every
// lane then skips, and GitHub reports the calling job as skipped. That is a
// verdict, not an absence, when ci-build-once SUCCEEDED and its outputs say no
// lane is reached; anything else (a failed or skipped build-once, an output
// that is missing or true) stays missing.
export const E2E_LANE_OUTPUTS = ["reaches-stack", "reaches-model", "reaches-handoff", "reaches-sandbox"];

/** True when ci-build-once's lane filter decided that no ci-web-e2e lane runs. */
export function e2eReachesNoLane(needs) {
  const build = needs["ci-build-once"];
  if (build?.result !== "success") return false;
  const outputs = build.outputs ?? {};
  return E2E_LANE_OUTPUTS.every((key) => outputs[key] === "false");
}

// A hosted job GitHub never gives a runner (scripts/ci/runner-acquired.mjs) ends
// with no step run, and its calling job's result is `abandoned` (not `failure`
// or `cancelled`), with its `outputs` empty (#3979). So the gate never reads a
// called workflow's own output for this: for every job that did not pass, it
// asks the jobs API (judgeCalledWorkflows) and passes the answers in as
// `attempts`:
//
//   pass       every job of it that did not pass was never acquired, and its
//              second attempt ran and passed: the job counts as passed.
//   not-run    GitHub had no macOS or Windows machine for a job on its last try,
//              and nothing else of the workflow failed. The job counts as
//              passed, with a warning that names it: GitHub's capacity does not
//              hold a pull request. The nightly run on main tests what was not
//              run here. A macOS or Windows job that ran and failed is `fail`.
//   no-runner  any other job got no runner on its last try. Nothing failed and nothing
//              ran: no verdict. The gate ends grey (ci-gate-superseded.mjs's
//              force-cancel of its own run), never green and never red.
//   fail       anything else, including a job that ran and failed.
//
// Without an answer (no token, the API failed) a job that did not pass fails.

/** A result that is not a pass: `failure`, `cancelled`, `abandoned`, or any value GitHub adds. */
export function didNotPass(result) {
  return result !== undefined && result !== "success" && result !== "skipped";
}

/**
 * @param {{stage: "fast"|"final", needs: Record<string,{result:string}>, run: Record<string,boolean>, draft: boolean, tiers: {jobs: Record<string,{tier:string}>}, attempts?: Record<string,{verdict:string, why:string[]}>}} input
 * @returns {{ok: boolean, problems: string[], noRunner: string[], notRun: string[], notices: string[]}}
 */
export function evaluate({ stage, needs, run, draft, tiers, attempts = {} }) {
  const problems = [];
  const noRunner = [];
  const notRun = [];
  const notices = [];
  const changes = needs.changes?.result;
  if (changes !== "success") {
    problems.push(`changes: ${changes ?? "missing"} — the path filter did not produce a verdict`);
    return { ok: false, problems, noRunner, notRun, notices };
  }
  for (const [id, job] of Object.entries(tiers.jobs)) {
    if (stage === "fast" && job.tier !== "fast") continue;
    const result = needs[id]?.result;
    if (result === undefined) {
      problems.push(`${id}: not in the gate's needs`);
    } else if (didNotPass(result)) {
      const a = attempts[id];
      const why = a?.why?.length ? ` (${a.why.join("; ")})` : "";
      if (a?.verdict === "pass") notices.push(`${id}: ${result}, but nothing failed${why}`);
      else if (a?.verdict === "not-run") notRun.push(`${id}: not tested on macOS or Windows${why}`);
      else if (a?.verdict === "no-runner") noRunner.push(`${id}: ${result}${why}`);
      else problems.push(`${id}: ${result}${why}`);
    } else if (run[id] === true && result !== "success") {
      // A draft never runs the heavy tier: the one `draft` problem below says so.
      if (draft && job.tier === "heavy") continue;
      if (id === "ci-web-e2e" && result === "skipped" && e2eReachesNoLane(needs)) continue;
      const why = job.tier === "heavy" ? "the fast tier did not pass" : "it did not run";
      problems.push(`${id}: missing (${result}; ${why})`);
    }
  }
  if (stage === "fast") {
    return { ok: problems.length === 0 && noRunner.length === 0, problems, noRunner, notRun, notices };
  }
  if (needs["fast-gate"]?.result !== "success") problems.push(`fast-gate: ${needs["fast-gate"]?.result ?? "missing"}`);
  if (draft) problems.unshift("draft: the pull request is a draft, so the heavy tier has not run — mark it ready for review (gh pr ready) once the fast tier is green");
  return { ok: problems.length === 0 && noRunner.length === 0, problems, noRunner, notRun, notices };
}

export async function main(env = process.env, log = console.log, err = console.error, { argv = process.argv, fetchImpl = fetch, wait = (ms) => new Promise((r) => setTimeout(r, ms)) } = {}) {
  const stage = argv[2] === "fast" ? "fast" : "final";
  const tiers = JSON.parse(fs.readFileSync(TIERS_FILE, "utf8"));
  const needs = JSON.parse(env.NEEDS || "{}");
  let run = {};
  try {
    run = JSON.parse(env.RUN || "{}");
  } catch {
    run = {};
  }
  // Only the jobs that did not pass are asked about; a failed lookup leaves them failed.
  const ids = Object.keys(tiers.jobs).filter((id) => didNotPass(needs[id]?.result));
  let attempts = {};
  if (ids.length && env.GITHUB_TOKEN) {
    try {
      attempts = await judgeCalledWorkflows(ids, env, fetchImpl, wait);
    } catch (e) {
      log(`::warning::could not read this run's jobs (${e.message}); a job that did not pass fails the gate`);
    }
  }
  const { ok, problems, noRunner, notRun, notices } = evaluate({ stage, needs, run, draft: env.DRAFT === "true", tiers, attempts });
  for (const [id, n] of Object.entries(needs)) log(`${String(n.result).padEnd(10)} ${id}`);
  for (const n of notices) log(`::notice::${n}`);
  for (const n of notRun) log(`::warning::${n}. GitHub had no machine; the nightly run on main tests it.`);
  const label = stage === "fast" ? "fast tier" : "ci-gate";
  if (problems.length) {
    for (const p of problems) err(`::error::${label}: ${p}`);
    for (const p of noRunner) err(`::error::${label}: ${p}`);
    return 1;
  }
  if (!ok) {
    // Only capacity: GitHub never ran a job, twice. No verdict, so grey, not red and not green.
    for (const p of noRunner) log(`::warning::${label}: ${p}`);
    log(`::warning::${label}: GitHub gave no hosted runner to a job (capacity, not a failure of this change); this run has no verdict and ends cancelled. Push again or re-run later.`);
    try {
      await cancelOwnRun(env, fetchImpl);
    } catch (e) {
      err(`::error::${label}: could not cancel this run to end it grey (${e.message}); failing instead, since a gate never passes for a job that did not run`);
      return 1;
    }
    // The runner stops this job once the cancel lands; if it never does, the gate fails.
    await wait(120_000);
    err(`::error::${label}: the run was not cancelled; failing, since a gate never passes for a job that did not run`);
    return 1;
  }
  log(stage === "fast" ? "the fast tier passed" : "every job that should have run passed");
  return 0;
}

if (isEntrypoint(import.meta.url)) main().then((code) => process.exit(code), (e) => { console.error(`::error::${e.message}`); process.exit(1); });
