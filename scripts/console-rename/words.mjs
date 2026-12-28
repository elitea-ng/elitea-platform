#!/usr/bin/env node
// The reviewed table of words of the console (decision: words go through a table, not through the address
// rules of apply.mjs). Each row is one phrase and its replacement, in the order they are applied; the
// longest phrase comes first so that a short one never cuts a long one.
//
//   node scripts/console-rename/words.mjs --only <prefix,prefix> [--dry-run]
//
// Reviewed rows only. Not in the table, and so not touched: "Admin consent URL" (a Microsoft term), the tab
// "Admin" of an agent, "administrator" for a person, role and permission names, `admin_scopes`,
// `administration_roles`, the stored mode `administration`, operation ids and Go and TypeScript names.

import { execFileSync } from 'node:child_process';
import { existsSync, readFileSync, statSync, writeFileSync } from 'node:fs';
import { join, resolve } from 'node:path';
import { pathToFileURL } from 'node:url';

import { PAST } from '../ci/check-console-words.mjs';

export const WORDS = [
  ['administration console', 'console'],
  ['Administration console', 'Console'],
  ['admin console', 'console'],
  ['Admin console', 'Console'],
  ['Admin Console', 'Console'],
  ['admin dashboard', 'console dashboard'],
  ["admin panel's", "console's"],
  ['admin panel', 'console'],
  ['Admin panel', 'Console'],
  ['admin ui:', 'console:'],
  ['admin ui ', 'console '],
  ['admin UI', 'console'],
  ['Admin UI', 'Console'],
  ['Elitea AI Admin', 'Elitea AI Console'],
  ['Elitea Admin', 'Elitea Console'],
  // A menu path: the first step of it is the console.
  ['Admin →', 'Console →'],
  ['Admin ›', 'Console ›'],
  ['Admin >', 'Console >'],
];

const TEXT = /\.(go|rs|md|mdx|ya?ml|json|txt|sh|mjs|cjs|js|ts|tsx|tpl|hcl|toml|sql|html|css)$|(^|\/)Containerfile$/;

// A comment of a source file is not text a person of the console reads; names inside the code are story 8.
const CODE_FILE = /\.(go|rs|tsx?|mjs|cjs|js|sh|hcl|tpl)$/;
const COMMENT_LINE = /^\s*(\/\/|\/\*|\*|#|--)/;

export function applyWords(text, file = '') {
  const lines = text.split('\n');
  const skipComments = CODE_FILE.test(file);
  return lines
    .map((line) => {
      if (skipComments && COMMENT_LINE.test(line)) return line;
      let out = line;
      for (const [from, to] of WORDS) out = out.split(from).join(to);
      return out;
    })
    .join('\n');
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  const args = process.argv.slice(2);
  const only = (args.includes('--only') ? args[args.indexOf('--only') + 1] : '').split(',').filter(Boolean);
  const dry = args.includes('--dry-run');
  const root = resolve('.');
  const files = execFileSync('git', ['ls-files', '-z'], { cwd: root, maxBuffer: 1 << 28 }).toString().split('\0').filter(Boolean);
  let changed = 0;
  for (const file of files) {
    if (!TEXT.test(file) || PAST.some((re) => re.test(file)) || (only.length && !only.some((p) => file.startsWith(p)))) continue;
    const path = join(root, file);
    if (!existsSync(path) || !statSync(path).isFile()) continue;
    const before = readFileSync(path, 'utf8');
    const after = applyWords(before, file);
    if (after !== before) {
      changed += 1;
      if (!dry) writeFileSync(path, after);
    }
  }
  console.log(`${changed} file(s) ${dry ? 'would change' : 'rewritten'}`);
}
