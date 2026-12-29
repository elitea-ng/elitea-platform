// A run on disk: run.json (what was asked) and results.jsonl (one line per
// finished task and repeat, appended as each one ends). A stopped run is
// resumed by running the same command again: a result that is on disk is not
// run twice. The file holds no token and no address of the deployment.
import { appendFileSync, existsSync, mkdirSync, readFileSync, statSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';

export const FORMAT = 1;

export const jobKey = (taskId, repeat) => `${taskId}#${repeat}`;

/** The results of a run directory, the last line of a job winning. A torn last line is ignored. */
export function readResults(dir) {
  const path = join(dir, 'results.jsonl');
  if (!existsSync(path)) return [];
  const byKey = new Map();
  for (const line of readFileSync(path, 'utf8').split('\n')) {
    if (line.trim() === '') continue;
    try {
      const result = JSON.parse(line);
      byKey.set(jobKey(result.taskId, result.repeat), result);
    } catch {
      // The run stopped in the middle of a line: that job runs again.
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

/**
 * Open a run directory for writing. A new directory gets `meta`; an existing
 * one must have been started with the same tasks, selection and repeats.
 */
export function openRun(dir, meta) {
  mkdirSync(dir, { recursive: true });
  const path = join(dir, 'run.json');
  if (existsSync(path)) {
    const old = readMeta(dir);
    for (const field of ['tasksDigest', 'repeats', 'taskIds']) {
      if (JSON.stringify(old[field]) !== JSON.stringify(meta[field])) {
        throw new Error(`${dir} was started with another ${field}; use a new --out directory or the same options to resume`);
      }
    }
  } else {
    writeFileSync(path, `${JSON.stringify({ format: FORMAT, ...meta }, null, 2)}\n`);
  }
  // A run that was killed in the middle of a line leaves it without its end:
  // the next result must start on a line of its own.
  const results = join(dir, 'results.jsonl');
  if (existsSync(results) && !readFileSync(results, 'utf8').endsWith('\n') && statSync(results).size > 0) appendFileSync(results, '\n');
  return {
    dir,
    append: (result) => appendFileSync(join(dir, 'results.jsonl'), `${JSON.stringify(result)}\n`),
  };
}
