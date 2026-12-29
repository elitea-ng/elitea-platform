#!/usr/bin/env node
/**
 * Store visual baselines in fewer bytes, losslessly (see `scripts/lib/png-lossless.mjs`).
 *
 *   node scripts/recompress-baselines.mjs --since <git-ref>
 *   node scripts/recompress-baselines.mjs [--target-bytes N] [--root <app dir>] [paths…]
 *
 * Always rewrites the baselines this branch added or changed (`--since`, a
 * `git diff` against the ref, and any paths given), then the largest of the
 * others, one at a time, only until the total of `e2e/snapshots` is at or under
 * `--target-bytes` (default: the 12 MiB budget of `check-visual-coverage.mjs`
 * less 250 KB of head room). A file is rewritten only when its pixels, decoded,
 * are the same bytes as before.
 */
import { execFileSync } from 'node:child_process';
import { readdir, readFile, stat, writeFile } from 'node:fs/promises';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import { recompressFiles } from './lib/png-lossless.mjs';

const here = path.dirname(fileURLToPath(import.meta.url));
const BUDGET_BYTES = 12 * 1024 * 1024;
const HEAD_ROOM_BYTES = 250_000;

function parseArgs(argv) {
  const args = { since: undefined, root: path.resolve(here, '..'), target: BUDGET_BYTES - HEAD_ROOM_BYTES, paths: [] };
  for (let i = 0; i < argv.length; i += 1) {
    if (argv[i] === '--since') args.since = argv[++i];
    else if (argv[i] === '--root') args.root = path.resolve(argv[++i]);
    else if (argv[i] === '--target-bytes') args.target = Number(argv[++i]);
    else args.paths.push(argv[i]);
  }
  return args;
}

async function pngsUnder(dir) {
  const found = [];
  for (const entry of await readdir(dir, { withFileTypes: true })) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) found.push(...(await pngsUnder(full)));
    else if (entry.name.endsWith('.png')) found.push(full);
  }
  return found;
}

const { since, root, target, paths } = parseArgs(process.argv.slice(2));
const snapshots = path.join(root, 'e2e/snapshots');
const all = await pngsUnder(snapshots);
const sizes = new Map(await Promise.all(all.map(async (file) => [file, (await stat(file)).size])));
const total = [...sizes.values()].reduce((sum, bytes) => sum + bytes, 0);

const changed = new Set(paths.map((file) => path.resolve(root, file)));
if (since !== undefined) {
  const names = execFileSync('git', ['diff', '--name-only', '--diff-filter=AM', `${since}...HEAD`, '--', 'e2e/snapshots'], {
    cwd: path.resolve(here, '..'),
    encoding: 'utf8',
  });
  for (const name of names.split('\n').filter((line) => line.endsWith('.png'))) changed.add(path.join(root, name.replace(/^apps\/elitea-web\//u, '')));
}
const mandatory = [...changed].filter((file) => sizes.has(file));
const optional = all.filter((file) => !changed.has(file)).sort((a, b) => sizes.get(b) - sizes.get(a));

const result = await recompressFiles({
  mandatory,
  optional,
  total,
  target,
  read: (file) => readFile(file),
  write: (file, data) => writeFile(file, data),
});
for (const { path: file, before, after } of result.rewritten) console.log(`${String(before).padStart(8)} -> ${String(after).padStart(8)}  ${path.relative(snapshots, file)}`);
console.log(`rewrote ${result.rewritten.length}, left ${result.skipped} as they were; ${total} -> ${result.total} bytes (target ${target}, budget ${BUDGET_BYTES})`);
