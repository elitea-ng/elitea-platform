#!/usr/bin/env node
// A gate (fast-gate, ci-gate) that finds its path filter CANCELLED reached no
// verdict. Two causes look alike from inside the run:
//
//   superseded  a newer push or `ready_for_review` started a newer CI run for the
//               same pull request, and the `ci-<pr>` concurrency group cancelled
//               this one. Nothing failed: the newer run carries the verdict.
//   anything else  the filter timed out, someone cancelled the only run, or the
//               run was cancelled for another reason. There is no verdict.
//
// The gates run with `if: always()` (check-tiering.mjs holds that), so on a
// superseded run they used to report "changes: cancelled" as a red failure for no
// failure (#3476). This script decides which case applies. On "superseded" the
// gate force-cancels its own run: the job ends CANCELLED (grey). A cancelled
// check never satisfies a required status check, so nothing can pass by absence.
// In every other case ci-gate.mjs decides: red, except for its one other grey
// path, a job GitHub never gave a runner (#3979), which uses cancelOwnRun below.
//
// Usage in a gate job: run before ci-gate.mjs. Exit 0 always; it only acts on the
// superseded case. Needs `actions: write` on the job for the force-cancel call.

import { isEntrypoint } from "./py-compat.mjs";

/**
 * True only when the path filter was cancelled AND a newer CI run of the same
 * pull request exists. `runs` are the workflow's pull_request runs of the PR's
 * head branch, as the Actions API lists them.
 * @param {{changes: string|undefined, runId: number, prNumber: number, runs: {id:number, event:string, pull_requests?: {number:number}[]}[]}} input
 */
export function superseded({ changes, runId, prNumber, runs }) {
  if (changes !== "cancelled") return false;
  if (!Number.isInteger(prNumber) || prNumber <= 0) return false;
  return runs.some(
    (r) =>
      r.id > runId &&
      r.event === "pull_request" &&
      (r.pull_requests ?? []).some((p) => p.number === prNumber),
  );
}

async function api(path, { method = "GET", token, base, fetchImpl = fetch } = {}) {
  const res = await fetchImpl(`${base}${path}`, {
    method,
    headers: { Authorization: `Bearer ${token}`, Accept: "application/vnd.github+json", "X-GitHub-Api-Version": "2022-11-28" },
  });
  if (!res.ok && res.status !== 202) throw new Error(`${method} ${path}: HTTP ${res.status}`);
  return res.status === 202 || res.status === 204 ? null : res.json();
}

/** Force-cancel this run (the gate job ends CANCELLED, grey). Needs `actions: write`. Throws on an API error. */
export async function cancelOwnRun(env, fetchImpl = fetch) {
  const repo = env.GITHUB_REPOSITORY;
  const runId = Number(env.GITHUB_RUN_ID);
  if (!repo || !runId || !env.GITHUB_TOKEN) throw new Error("GITHUB_REPOSITORY, GITHUB_RUN_ID or GITHUB_TOKEN is not set");
  await api(`/repos/${repo}/actions/runs/${runId}/force-cancel`, { method: "POST", token: env.GITHUB_TOKEN, base: env.GITHUB_API_URL || "https://api.github.com", fetchImpl });
}

export async function main(env = process.env, log = console.log, { fetchImpl = fetch, wait = (ms) => new Promise((r) => setTimeout(r, ms)) } = {}) {
  const needs = JSON.parse(env.NEEDS || "{}");
  const changes = needs.changes?.result;
  if (changes !== "cancelled") return 0;
  const repo = env.GITHUB_REPOSITORY;
  const runId = Number(env.GITHUB_RUN_ID);
  const prNumber = Number(env.PR_NUMBER);
  const branch = env.HEAD_REF;
  const token = env.GITHUB_TOKEN;
  const base = env.GITHUB_API_URL || "https://api.github.com";
  if (!repo || !runId || !prNumber || !branch || !token) {
    log("ci-gate-superseded: not a pull request run with a token; the gate decides");
    return 0;
  }
  let runs;
  try {
    const wf = (await api(`/repos/${repo}/actions/runs/${runId}`, { token, base, fetchImpl })).workflow_id;
    const q = new URLSearchParams({ event: "pull_request", branch, per_page: "20" });
    runs = (await api(`/repos/${repo}/actions/workflows/${wf}/runs?${q}`, { token, base, fetchImpl })).workflow_runs;
  } catch (e) {
    // A listing that failed proves nothing: the gate fails red.
    log(`::warning::ci-gate-superseded: could not list the runs (${e.message}); the gate decides`);
    return 0;
  }
  if (!superseded({ changes, runId, prNumber, runs })) {
    log("ci-gate-superseded: the path filter was cancelled and no newer run exists; the gate fails");
    return 0;
  }
  log(`::notice::a newer CI run of #${prNumber} supersedes run ${runId}; cancelling this run (grey), the newer run carries the verdict`);
  await cancelOwnRun(env, fetchImpl);
  // The runner stops this job once the cancel lands; wait so ci-gate.mjs never
  // reaches its red verdict first.
  await wait(120_000);
  return 0;
}

if (isEntrypoint(import.meta.url)) main().then((c) => process.exit(c), (e) => { console.log(`::warning::ci-gate-superseded: ${e.message}; the gate decides`); process.exit(0); });
