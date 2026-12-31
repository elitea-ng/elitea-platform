// The list of jobs of a run, and what it costs in requests. A job is one case,
// one phrasing, one catalogue size and one repeat.
import { generateCatalogue } from './catalogue.mjs';
import { selectCases, WORLDS } from './cases.mjs';
import { MARK_SIZE } from './score.mjs';
import { MAX_REPLIES, MAX_STEPS } from './sim.mjs';
import { seedOf } from './rng.mjs';

export const DEFAULT_REPEATS = 3;
export const DEFAULT_SIZES = [MARK_SIZE];
/** The groups that are also run at the other sizes (the pick and "nothing fits" cases); the others run at the size of the marks. */
export const SIZED_GROUPS = new Set(['pick', 'nothing']);

export const jobKey = (job) => `${job.caseId}#${job.request}#${job.size}#${job.repeat}`;

/** The jobs of a run. Every size is given; the marks are read at MARK_SIZE, so it is always part of the run. */
export function buildJobs({ kinds, sizes = DEFAULT_SIZES, repeats = DEFAULT_REPEATS, toolkitsLaunchable, only }) {
  const { selected, skipped } = selectCases(kinds, { toolkitsLaunchable, only });
  const all = [...new Set([MARK_SIZE, ...sizes])].sort((a, b) => a - b);
  const jobs = [];
  for (const c of selected) {
    const caseSizes = SIZED_GROUPS.has(c.group) ? all : [MARK_SIZE];
    for (const size of caseSizes) {
      for (const [request] of c.requests.entries()) {
        for (let repeat = 0; repeat < repeats; repeat++) jobs.push({ caseId: c.id, group: c.group, world: c.world, size, request, repeat });
      }
    }
  }
  return { jobs, selected, skipped, sizes: all };
}

/** The catalogue of a world at a size. Deterministic from the seed. */
export function catalogueFor({ seed, world, size, kinds }) {
  if (!(world in WORLDS)) throw new Error(`unknown world ${world}`);
  return generateCatalogue({ seed, size, anchors: WORLDS[world], kinds });
}

/** The seed of the model's sampling for one job, so that a rerun asks the same. */
export const jobSeed = (seed, job) => seedOf(seed, jobKey(job)) % 2_000_000_000;

/** What a run costs in model requests: the least, the usual, the most (MAX_STEPS requests in each turn, and a turn more for each reply). */
export function costOf({ jobs, tokenCalls }) {
  const least = jobs.length * 1;
  const usual = jobs.length * 3;
  const most = jobs.length * MAX_STEPS * (1 + MAX_REPLIES);
  return { jobs: jobs.length, least: least + tokenCalls, usual: usual + tokenCalls, most: most + tokenCalls };
}
