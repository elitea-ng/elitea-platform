#!/usr/bin/env node
// The E2E recent-sign-in window stays in the E2E stacks (ADR-0059 R4.1, #2547).
//
// From R4.1 every critical administration action asks for a sign-in younger
// than ELITEA_SESSION_REAUTHENTICATION_MAX_AGE (15 minutes by default). The
// E2E journeys run critical actions from sessions signed in once at setup,
// so the E2E stacks set the window to 24h. That value must never reach a
// path an operator deploys from: the chart, the standalone compose files and
// launchers, or any workflow other than the two E2E ones.
//
// The check reads every tracked file under deploy/ and .github/ that assigns
// the variable. In an E2E file (E2E_FILES) any value is allowed. Everywhere
// else, the assignment must leave the product default in force: empty (the
// chart, whose main service then applies 15m) or 15m, by literal or as the
// default of an environment pass-through.
//
//   node scripts/ci/check-e2e-reauth-window.mjs

import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import process from 'node:process';
import { fileURLToPath } from 'node:url';

export const VARIABLE = 'ELITEA_SESSION_REAUTHENTICATION_MAX_AGE';

// The files of the E2E stacks: their window is the journeys' own.
export const E2E_FILES = new Set([
  'deploy/docker-compose.e2e-standalone.yml',
  'deploy/native/e2e-standalone.mjs',
  '.github/workflows/ci-web-e2e.yml',
  '.github/workflows/ci-web-e2e-native.yml',
]);

// The values that leave the product default in force, quotes removed.
const DEFAULT_VALUES = new Set([
  '',
  '15m',
  `\${${VARIABLE}:-15m}`,
  `\${${VARIABLE}:-}`,
  `d(${VARIABLE},15m)`,
]);

const ASSIGNMENT = new RegExp(`^\\s*${VARIABLE}\\s*[:=]\\s*(.*?)\\s*,?\\s*$`);

function isComment(line) {
  const trimmed = line.trim();
  return trimmed.startsWith('#') || trimmed.startsWith('//');
}

// valueOf normalises an assignment's right-hand side: quotes and spaces out.
export function valueOf(raw) {
  return raw.replace(/["'`\s]/g, '');
}

// findings answers one line per assignment outside the E2E files that does
// not leave the default in force.
export function findings(files) {
  const out = [];
  for (const { file, text } of files) {
    if (E2E_FILES.has(file)) continue;
    text.split('\n').forEach((line, index) => {
      if (isComment(line)) return;
      const match = ASSIGNMENT.exec(line);
      if (match === null) return;
      if (!DEFAULT_VALUES.has(valueOf(match[1]))) {
        out.push(`${file}:${index + 1}: ${VARIABLE} is set to ${match[1]}; only the E2E stacks (${[...E2E_FILES].join(', ')}) may change the window`);
      }
    });
  }
  return out;
}

function trackedFiles(repo) {
  const listed = execFileSync('git', ['ls-files', '-z', '--', 'deploy', '.github'], { cwd: repo, encoding: 'utf8' });
  return listed.split('\0').filter((file) => file !== '');
}

export function check(repo) {
  const files = trackedFiles(repo)
    .map((file) => ({ file, full: path.join(repo, file) }))
    .filter(({ full }) => fs.statSync(full, { throwIfNoEntry: false })?.isFile() === true)
    .map(({ file, full }) => ({ file, text: fs.readFileSync(full, 'utf8') }))
    .filter(({ text }) => text.includes(VARIABLE));
  return findings(files);
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const repo = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');
  const problems = check(repo);
  for (const problem of problems) console.error(`::error::${problem}`);
  if (problems.length > 0) process.exit(1);
  console.log('check-e2e-reauth-window: the recent-sign-in window is the product default outside the E2E stacks');
}
