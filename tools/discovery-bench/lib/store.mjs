// A run on disk: run.json (what was asked), jobs.jsonl (one line per finished
// job, the transcript the scorer reads), result.json and report.md (what the
// scorer made of them). A stopped run is resumed by running the same command
// again: a job that is on disk is not run twice. No file holds an address, a
// token or a model name.
import { appendFileSync, existsSync, mkdirSync, readFileSync, statSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';

export const FORMAT = 1;

export function readJobs(dir) {
  const path = join(dir, 'jobs.jsonl');
  if (!existsSync(path)) return [];
  const byKey = new Map();
  for (const line of readFileSync(path, 'utf8').split('\n')) {
    if (line.trim() === '') continue;
    try {
      const job = JSON.parse(line);
      byKey.set(job.key, job);
    } catch {
      // A torn last line: that job runs again.
    }
  }
  return [...byKey.values()];
}

export function readMeta(dir) {
  const path = join(dir, 'run.json');
  if (!existsSync(path)) throw new Error(`${dir} is not a run directory (no run.json)`);
  const meta = JSON.parse(readFileSync(path, 'utf8'));
  if (meta.format !== FORMAT) throw new Error(`${dir} has format ${meta.format}; this tool reads format ${FORMAT}`);
  return meta;
}

/** Open a run directory for writing. An existing one must have been started with the same plan. */
export function openRun(dir, meta) {
  mkdirSync(dir, { recursive: true });
  const path = join(dir, 'run.json');
  if (existsSync(path)) {
    const old = readMeta(dir);
    for (const field of ['mode', 'modelClass', 'kinds', 'sizes', 'repeats', 'seed', 'caseIds']) {
      if (JSON.stringify(old[field]) !== JSON.stringify(meta[field])) throw new Error(`${dir} was started with another ${field}; use a new --out directory or the same options to resume`);
    }
  } else {
    writeFileSync(path, `${JSON.stringify({ format: FORMAT, ...meta }, null, 2)}\n`);
  }
  const jobs = join(dir, 'jobs.jsonl');
  if (existsSync(jobs) && statSync(jobs).size > 0 && !readFileSync(jobs, 'utf8').endsWith('\n')) appendFileSync(jobs, '\n');
  return { dir, append: (job) => appendFileSync(jobs, `${JSON.stringify(job)}\n`) };
}

export function writeText(dir, name, text) {
  writeFileSync(join(dir, name), text);
}
