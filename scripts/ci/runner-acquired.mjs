#!/usr/bin/env node
// Was a hosted job ever given a runner? And did a called workflow fail, or did
// GitHub just never run part of it?
//
// GitHub gives a hosted job three tries at a runner, five minutes apart. When
// none takes it, GitHub ends the job about 15 minutes after it was queued, with
// no runner, no step, and the annotation "The job was not acquired by Runner of
// type hosted even after multiple attempts". Nothing of ours ran, so it is
// neither a pass nor a failure of the change. On 2026-11-23 it ended
// ci-desktop.yml's macOS host five times, and on 2026-12-16 both macOS jobs of
// PR #3928 (GitHub's macOS arm64 capacity: its own notice on those jobs).
//
// The jobs API reports such a job as conclusion `cancelled`. The expression
// context does NOT: `needs.<job>.result` is `abandoned`, a value GitHub does not
// document, and a calling job whose workflow holds one is `abandoned` too, with
// its `outputs` empty (run 49859250761: the verdict job set `verdict=fail`,
// ci-gate read `"outputs": {}`). So nothing here or in the workflows compares a
// result with a list of failure words: a result that is not `success` or
// `skipped` is "did not pass", and the API decides why (#3979).
//
//   probe    (the `*-runner` job of ci-desktop.yml and ci-local-tools-macos.yml)
//            reads this run attempt's jobs and the job's check-run annotations,
//            and writes `not-acquired=true|false` to $GITHUB_OUTPUT. Only all
//            three signs together are "never acquired": a job that timed out,
//            failed, or was cancelled by a newer push has a runner, steps, or
//            another message, and gets no second attempt. Env: GITHUB_TOKEN,
//            GITHUB_REPOSITORY, GITHUB_RUN_ID, GITHUB_RUN_ATTEMPT, JOB_NAME
//            (the job's `name:`).
//
//   judgeCalledWorkflow (ci-gate.mjs) reads a called workflow's jobs in this
//            run when the calling job did not pass: `pass` only when at least
//            one job was never acquired and its second attempt (same name +
//            SECOND_SUFFIX) passed, and every other job passed or was skipped, `no-runner` when a job got no runner on
//            its last try (nothing failed, nothing ran: the gate ends grey),
//            `not-run` when every such job asked for a macOS or Windows
//            machine (the gate passes with a warning; the nightly run on main
//            tests what the pull request did not),
//            `fail` otherwise. A job that ran and failed is always `fail`.

import fs from "node:fs";

import { isEntrypoint } from "./py-compat.mjs";

export const NOT_ACQUIRED = /was not acquired by Runner/i;
/** A second attempt's `name:` is the first attempt's plus this (runner-acquired.test.mjs holds the workflows to it). */
export const SECOND_SUFFIX = " — second attempt (the first got no runner)";

/** A job that asks GitHub for a macOS or Windows machine: we have no such runners of our own. */
export function wantsMacOrWindows(job) {
  return (job.labels ?? []).some((label) => /^(macos|windows)-/.test(String(label)));
}

const passed = (conclusion) => conclusion === "success" || conclusion === "skipped";

/** True when GitHub never gave this job a runner: completed, not a success, no runner, no step, and GitHub's annotation. */
export function neverAcquired(job, annotations) {
  if (!job || job.status !== "completed" || job.conclusion === "success") return false;
  if (job.runner_name) return false;
  if ((job.steps ?? []).length > 0) return false;
  return (annotations ?? []).some((a) => NOT_ACQUIRED.test(String(a.message ?? "")));
}

/** Whether a job is worth an annotations call: completed, not passed, no runner, no step. */
export function mightBeNeverAcquired(job) {
  return job?.status === "completed" && !passed(job.conclusion) && !job.runner_name && (job.steps ?? []).length === 0;
}

/** The one job of the run with this name (a called workflow's jobs are named "<caller job> / <name>"). */
export function findJob(jobs, name) {
  const found = jobs.filter((j) => j.name === name || String(j.name).endsWith(` / ${name}`));
  if (found.length !== 1) throw new Error(`expected one job named "${name}" in this run, found ${found.length}`);
  return found[0];
}

/**
 * The verdict on a called workflow from its jobs in this run.
 * @param {string} id the calling job's id in ci.yml (its jobs are named "<id> / <name>")
 * @param {{id:number, name:string, status:string, conclusion:string|null, runner_name?:string|null, steps?:unknown[], labels?:string[]}[]} jobs this run's jobs
 * @param {Record<number, {message?:string}[]>} annotations check-run annotations by job id (for the jobs mightBeNeverAcquired names)
 * @returns {{verdict: "pass"|"fail"|"no-runner"|"not-run", why: string[]}}
 */
export function judgeCalledWorkflow(id, jobs, annotations) {
  const mine = jobs.filter((j) => String(j.name).startsWith(`${id} / `));
  if (mine.length === 0) return { verdict: "fail", why: [`${id}: none of its jobs is in this run`] };
  const byName = new Map(mine.map((j) => [j.name, j]));
  const fails = [];
  const noRunner = [];
  const retried = [];
  let onlyMacOrWindows = true;
  const noMachine = (job, why) => {
    noRunner.push(`${job.name}: ${why}`);
    if (!wantsMacOrWindows(job)) onlyMacOrWindows = false;
  };
  for (const job of mine) {
    if (passed(job.conclusion)) continue;
    const never = neverAcquired(job, annotations[job.id]);
    if (job.name.endsWith(SECOND_SUFFIX)) {
      // Never acquired twice is capacity; a second attempt that ran and did not pass is a failure.
      if (never) noMachine(job, "never acquired by a runner either");
      else fails.push(`${job.name}: ${job.conclusion}`);
      continue;
    }
    if (!never) {
      fails.push(`${job.name}: ${job.conclusion}`);
      continue;
    }
    const second = byName.get(job.name + SECOND_SUFFIX);
    if (!second) noMachine(job, "never acquired by a runner, and it has no second attempt");
    else if (second.conclusion === "success") retried.push(`${job.name}: never acquired by a runner; the second attempt ran and passed`);
    else if (second.conclusion === "skipped") fails.push(`${job.name}: never acquired by a runner, and its second attempt was skipped (did the probe fail?)`);
    // Any other second-attempt result is judged on its own row above.
  }
  if (fails.length) return { verdict: "fail", why: [...fails, ...noRunner] };
  if (noRunner.length) return { verdict: onlyMacOrWindows ? "not-run" : "no-runner", why: [...noRunner, ...retried] };
  // `pass` needs positive evidence: a never-acquired job whose second attempt passed.
  // A workflow that did not pass while every job reads success or skipped is unexplained.
  if (retried.length === 0) return { verdict: "fail", why: [`${id}: it did not pass, but no job of it failed or was retried`] };
  return { verdict: "pass", why: retried };
}

// Waits before the 2nd, 3rd and 4th try of a GET the API answered with a 5xx or
// 429, or that failed in transit. A probe that gave up on one 502 ended PR
// #4014's macOS host red: the job had never been given a runner, the probe
// failed, and no second attempt started. A 4xx other than 429 is an answer, not
// a hiccup, and is not retried.
export const RETRY_DELAYS_MS = [2000, 5000, 10000];

const sleepMs = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

/** Whether an HTTP status is worth asking again: a server error or a rate limit. */
export function retryable(status) {
  return status >= 500 || status === 429;
}

/** A GET against this repository's REST API, retried on a 5xx, a 429 or a network error. */
export function githubGet(env, fetchImpl = fetch, wait = sleepMs) {
  for (const key of ["GITHUB_TOKEN", "GITHUB_REPOSITORY"]) {
    if (!env[key]) throw new Error(`${key} is not set`);
  }
  const api = env.GITHUB_API_URL || "https://api.github.com";
  return async (url) => {
    for (let attempt = 0; ; attempt++) {
      let response;
      try {
        response = await fetchImpl(`${api}/repos/${env.GITHUB_REPOSITORY}/${url}`, {
          headers: { Authorization: `Bearer ${env.GITHUB_TOKEN}`, Accept: "application/vnd.github+json", "X-GitHub-Api-Version": "2022-11-28" },
        });
      } catch (e) {
        if (attempt >= RETRY_DELAYS_MS.length) throw new Error(`${url}: ${e.message}`);
        await wait(RETRY_DELAYS_MS[attempt]);
        continue;
      }
      if (response.ok) return response.json();
      if (!retryable(response.status) || attempt >= RETRY_DELAYS_MS.length) throw new Error(`${url}: HTTP ${response.status}`);
      await wait(RETRY_DELAYS_MS[attempt]);
    }
  };
}

// Jobs per page. GitHub builds a page of jobs (with their steps) within about
// ten seconds or answers 502. A CI run here holds about 130 jobs: on PR #4014's
// run (50060610800) a page of 100 answered 502 on every try after 11 s, 50
// took 9 s and 30 took 4 s. So the pages are small, and a retry is for a
// hiccup, not for a page that is too big to build.
export const JOBS_PER_PAGE = 30;
// A listing holds at most 1000 jobs (GitHub's limit), so this many pages cover it.
const MAX_JOB_PAGES = Math.ceil(1000 / JOBS_PER_PAGE);

/** Every job of a listing (`actions/runs/<id>/attempts/<n>/jobs` or `actions/runs/<id>/jobs?filter=latest`), all pages. */
export async function listJobs(get, path) {
  const jobs = [];
  const sep = path.includes("?") ? "&" : "?";
  for (let page = 1; page <= MAX_JOB_PAGES; page++) {
    const batch = (await get(`${path}${sep}per_page=${JOBS_PER_PAGE}&page=${page}`)).jobs ?? [];
    jobs.push(...batch);
    if (batch.length < JOBS_PER_PAGE) break;
  }
  return jobs;
}

export async function probe(env, fetchImpl = fetch, log = console.log, wait = sleepMs) {
  for (const key of ["GITHUB_RUN_ID", "JOB_NAME"]) {
    if (!env[key]) throw new Error(`${key} is not set`);
  }
  const get = githubGet(env, fetchImpl, wait);
  const attempt = env.GITHUB_RUN_ATTEMPT || "1";
  const jobs = await listJobs(get, `actions/runs/${env.GITHUB_RUN_ID}/attempts/${attempt}/jobs`);
  const job = findJob(jobs, env.JOB_NAME);
  const annotations = await get(`check-runs/${job.id}/annotations?per_page=100`);
  const result = neverAcquired(job, annotations);
  log(`${job.name} (job ${job.id}): ${job.status}/${job.conclusion}, runner ${JSON.stringify(job.runner_name ?? null)}, ${(job.steps ?? []).length} step(s)`);
  for (const a of annotations) log(`  ${a.annotation_level}: ${a.message}`);
  log(result ? "never acquired by a runner: one second attempt" : "it was acquired (or ended for another reason): no second attempt");
  return result;
}

/**
 * judgeCalledWorkflow for each of `ids`, from this run's latest jobs (a re-run's
 * jobs replace the ones they re-ran). One listing, and one annotations call per
 * job that might never have been acquired.
 * @returns {Promise<Record<string, {verdict: string, why: string[]}>>}
 */
export async function judgeCalledWorkflows(ids, env, fetchImpl = fetch, wait = sleepMs) {
  if (ids.length === 0) return {};
  if (!env.GITHUB_RUN_ID) throw new Error("GITHUB_RUN_ID is not set");
  const get = githubGet(env, fetchImpl, wait);
  const jobs = await listJobs(get, `actions/runs/${env.GITHUB_RUN_ID}/jobs?filter=latest`);
  const annotations = {};
  for (const job of jobs) {
    if (ids.some((id) => String(job.name).startsWith(`${id} / `)) && mightBeNeverAcquired(job)) {
      annotations[job.id] = await get(`check-runs/${job.id}/annotations?per_page=100`);
    }
  }
  return Object.fromEntries(ids.map((id) => [id, judgeCalledWorkflow(id, jobs, annotations)]));
}

export async function main(argv = process.argv, env = process.env, log = console.log, fetchImpl = fetch) {
  const mode = argv[2];
  if (mode !== "probe") throw new Error(`usage: runner-acquired.mjs probe (got ${mode ?? "nothing"})`);
  const line = `not-acquired=${(await probe(env, fetchImpl, log)) ? "true" : "false"}\n`;
  if (env.GITHUB_OUTPUT) fs.appendFileSync(env.GITHUB_OUTPUT, line);
  return 0;
}

if (isEntrypoint(import.meta.url)) {
  main().then(
    (code) => process.exit(code),
    (error) => {
      console.error(`::error::${error.message}`);
      process.exit(1);
    },
  );
}
