// The drivers: a pool of parallel jobs, the offline run (a model endpoint), the
// run against a deployment (its public API), and the paired figures. Each job
// is appended to the run directory as it ends, so a stopped run resumes.
import { writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { CASES, answersOf } from './cases.mjs';
import { catalogueFor, jobKey, jobSeed } from './plan.mjs';
import { runLiveJob, runPaired } from './live.mjs';
import { createLedger, createWorld, removeLedger } from './deploy.mjs';
import { runJob } from './sim.mjs';
import { bootstrap, percentile } from './stats.mjs';

export const MAX_PARALLEL = 16;
export const DEFAULT_PARALLEL = 4;
const CASE_BY_ID = new Map(CASES.map((c) => [c.id, c]));

export function parallelism(text) {
  if (text === undefined) return DEFAULT_PARALLEL;
  const n = Number(text);
  if (!Number.isInteger(n) || n < 1 || n > MAX_PARALLEL) throw new Error(`--parallel must be a whole number from 1 to ${MAX_PARALLEL}`);
  return n;
}

/** Run `worker` over `items`, at most `limit` at a time. A stopped signal lets the running ones end and starts no more. */
export async function runPool(items, limit, worker, signal) {
  const queue = [...items];
  const lane = async () => {
    for (let item = queue.shift(); item !== undefined && !signal?.aborted; item = queue.shift()) await worker(item);
  };
  await Promise.all(Array.from({ length: Math.min(limit, items.length) }, lane));
}

const stamp = (job) => ({ key: jobKey(job), caseId: job.caseId, group: job.group, world: job.world, size: job.size, request: job.request, repeat: job.repeat });

/** The jobs that are not on disk yet. An errored job is run again only with `retryErrors`. */
export const pending = (jobs, done, retryErrors = false) => {
  const byKey = new Map(done.map((d) => [d.key, d]));
  return jobs.filter((j) => {
    const old = byKey.get(jobKey(j));
    return old === undefined || (retryErrors && old.error !== undefined);
  });
};

/** The offline run: every job asks the model endpoint, with the tools answered here. */
export async function runOffline({ chat, jobs, kinds, seed, mode = 'legacy', store, parallel, signal, log = () => {} }) {
  const catalogues = new Map();
  const catalogue = (job) => {
    const key = `${job.world}@${job.size}`;
    if (!catalogues.has(key)) catalogues.set(key, catalogueFor({ seed, world: job.world, size: job.size, kinds }));
    return catalogues.get(key);
  };
  let finished = 0;
  await runPool(jobs, parallel, async (job) => {
    const c = CASE_BY_ID.get(job.caseId);
    let record;
    try {
      const transcript = await runJob({ chat, catalogue: catalogue(job), context: c.context ?? [], request: c.requests[job.request], answers: answersOf(c, job.request), seed: jobSeed(seed, job), mode });
      record = { ...stamp(job), transcript };
    } catch (error) {
      record = { ...stamp(job), error: error instanceof Error ? error.message : String(error) };
    }
    store.append(record);
    finished++;
    log(`[${finished}/${jobs.length}] ${job.caseId} #${job.request}.${job.repeat} @${job.size} ${record.error ? `error: ${record.error}` : `${record.transcript.launches.length} launch(es), ${record.transcript.ended}`}`);
  }, signal);
}

/** The run against a deployment: for each world and size, create the items, run the jobs, remove the items. */
export async function runLive({ ctx, jobs, kinds, seed, store, parallel, signal, log = () => {}, pairedPrompts = null, pairedRepeats = 0 }) {
  const { client, projectId, ledger } = ctx;
  const groups = new Map();
  for (const job of jobs) {
    const key = `${job.world}@${job.size}`;
    groups.set(key, [...(groups.get(key) ?? []), job]);
  }
  let finished = 0;
  let paired = null;
  for (const [key, group] of groups) {
    if (signal?.aborted) break;
    const [world, size] = key.split('@');
    const catalogue = catalogueFor({ seed, world, size: Number(size), kinds });
    log(`creating ${catalogue.items.length} items for ${key}`);
    const idMap = await createWorld({ client, projectId, catalogue, ledger, signal });
    const local = { ...ctx, idMap };
    try {
      await runPool(group, parallel, async (job) => {
        const c = CASE_BY_ID.get(job.caseId);
        let record;
        try {
          const transcript = await runLiveJob(local, { context: c.context ?? [], request: c.requests[job.request], answers: answersOf(c, job.request), label: `${job.caseId} ${job.request}.${job.repeat}` });
          record = { ...stamp(job), transcript };
        } catch (error) {
          record = { ...stamp(job), error: error instanceof Error ? error.message : String(error) };
        }
        store.append(record);
        finished++;
        log(`[${finished}/${jobs.length}] ${job.caseId} #${job.request}.${job.repeat} @${job.size} ${record.error ? `error: ${record.error}` : `${record.transcript.launches.length} launch(es), ${record.transcript.ended}`}`);
      }, signal);
      if (pairedPrompts && pairedRepeats > 0 && world === 'main' && Number(size) === 50 && !signal?.aborted) paired = await runPaired(local, { prompts: pairedPrompts, repeats: pairedRepeats });
    } finally {
      const left = await removeLedger({ client, projectId, ledger });
      log(`removed ${left.removed} items of ${key}${left.left > 0 ? `; ${left.left} are left in the ledger (bench.mjs cleanup)` : ''}`);
    }
  }
  return { paired };
}

/** The measures of the paired runs: the added time to first token at p50 and p95, and the added prompt tokens. */
export function pairedMeasures(paired) {
  if (!paired || paired.pairs.length < 2) return { figures: {}, summary: paired ? { pairs: paired.pairs.length, dropped: paired.dropped } : null };
  const timed = paired.pairs.filter((p) => Number.isFinite(p.on.ms) && Number.isFinite(p.off.ms));
  const diff = (items, p) => percentile(items.map((x) => x.on.ms), p) - percentile(items.map((x) => x.off.ms), p);
  const figures = {};
  if (timed.length >= 2) {
    figures.ttft_p50 = { n: timed.length, value: diff(timed, 50), interval: bootstrap(timed, (items) => diff(items, 50)) };
    figures.ttft_p95 = { n: timed.length, value: diff(timed, 95), interval: bootstrap(timed, (items) => diff(items, 95)) };
  }
  const counted = paired.pairs.filter((p) => Number.isFinite(p.on.tokens) && Number.isFinite(p.off.tokens));
  if (counted.length > 0) {
    const added = counted.map((p) => p.on.tokens - p.off.tokens);
    figures.added_tokens_on = { n: counted.length, value: Math.max(...added), interval: null, detail: `measured by the platform's own count, 50 items, the most of ${counted.length} pairs` };
  }
  return { figures, summary: { pairs: paired.pairs.length, dropped: paired.dropped } };
}

/** The ledger on disk, so that `cleanup` can remove what a stopped run left. */
export function fileLedger(dir) {
  const path = join(dir, 'created.json');
  return createLedger({ write: (entries) => writeFileSync(path, `${JSON.stringify(entries, null, 2)}\n`) });
}
