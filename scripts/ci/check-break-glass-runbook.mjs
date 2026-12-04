#!/usr/bin/env node
// The break-glass runbook guard of ADR-0059 R2.10b (#2605).
//
// The runbook is read on the worst day: the identity provider is down and
// somebody follows a link from an alert, a posture check or the hardening
// checklist to one section. A section that was renamed or deleted turns that
// link into the top of a long page. So this guard holds the sections the ADR
// requires by their anchors, and every link to the runbook to an anchor that
// exists:
//
//   * the quarterly drill;
//   * the database outage (out of scope for break-glass);
//   * the environment repair (Main does not start);
//   * issuing a credential at incident time (the normal path);
//   * the level to issue for an identity provider repair (super_admin);
//   * the address inside a configured source range.
//
// An anchor is the heading's slug as Starlight makes it (github-slugger:
// lower case, punctuation removed, spaces to hyphens).
//
//   node scripts/ci/check-break-glass-runbook.mjs

import fs from 'node:fs';
import path from 'node:path';
import process from 'node:process';
import { fileURLToPath } from 'node:url';

export const DOCS = 'apps/elitea-docs/src/content/docs';
export const RUNBOOK = `${DOCS}/deployment/break-glass-runbook.mdx`;
export const RUNBOOK_ROUTE = '/deployment/break-glass-runbook';

// The anchors the ADR requires, with what each one is for.
export const REQUIRED_ANCHORS = Object.freeze({
  'quarterly-drill': 'the quarterly drill',
  'the-database-is-down': 'the database outage',
  'repair-the-environment-first': 'the environment repair',
  'issue-a-credential-at-incident-time': 'issuing a credential at incident time',
  'the-level-for-an-identity-provider-repair': 'the level to issue for an identity provider repair',
  'the-address-inside-the-source-range': 'the address inside a configured source range',
});

// slug is github-slugger's rule for the ASCII headings of these docs.
export function slug(heading) {
  return heading
    .trim()
    .toLowerCase()
    .replace(/`/g, '')
    .replace(/[^\p{L}\p{N}\s_-]/gu, '')
    .replace(/\s/g, '-');
}

// anchors answers the slugs of a page's Markdown headings, outside code
// fences. A repeated heading gets -1, -2, as Starlight numbers it.
export function anchors(source) {
  const seen = new Map();
  const found = new Set();
  let fenced = false;
  for (const line of source.split('\n')) {
    if (/^\s*(```|~~~)/.test(line)) {
      fenced = !fenced;
      continue;
    }
    if (fenced) continue;
    const heading = line.match(/^#{2,6}\s+(.+?)\s*#*\s*$/);
    if (!heading) continue;
    const base = slug(heading[1]);
    const count = seen.get(base) ?? 0;
    seen.set(base, count + 1);
    found.add(count === 0 ? base : `${base}-${count}`);
  }
  return found;
}

// linkedAnchors answers each `/deployment/break-glass-runbook#anchor` link of
// a page (and `#anchor` links of the runbook itself).
export function linkedAnchors(source, { self = false } = {}) {
  const links = [...source.matchAll(/\/deployment\/break-glass-runbook#([A-Za-z0-9_-]+)/g)].map((m) => m[1]);
  if (self) links.push(...[...source.matchAll(/\]\(#([A-Za-z0-9_-]+)\)/g)].map((m) => m[1]));
  return links;
}

// check answers the problems: a required anchor that is missing, and a link
// (from any docs page, `pages` as [path, source]) to an anchor that is not.
export function check(runbook, pages) {
  const present = anchors(runbook);
  const problems = [];
  for (const [anchor, what] of Object.entries(REQUIRED_ANCHORS)) {
    if (!present.has(anchor)) problems.push(`${RUNBOOK} has no section for ${what} (#${anchor})`);
  }
  for (const [page, source] of pages) {
    for (const anchor of linkedAnchors(source, { self: page === RUNBOOK })) {
      if (!present.has(anchor)) problems.push(`${page} links to ${RUNBOOK_ROUTE}#${anchor}, which the runbook does not have`);
    }
  }
  return problems;
}

function docsPages(root) {
  const pages = [];
  const walk = (dir) => {
    for (const entry of fs.readdirSync(path.join(root, dir), { withFileTypes: true })) {
      const relative = `${dir}/${entry.name}`;
      if (entry.isDirectory()) walk(relative);
      else if (/\.mdx?$/.test(entry.name)) pages.push([relative, fs.readFileSync(path.join(root, relative), 'utf8')]);
    }
  };
  walk(DOCS);
  return pages;
}

function main() {
  const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');
  const runbook = fs.readFileSync(path.join(root, RUNBOOK), 'utf8');
  const problems = check(runbook, docsPages(root));
  for (const problem of problems) console.error(`::error::${problem}`);
  if (problems.length === 0) {
    console.log(`break-glass runbook: ${Object.keys(REQUIRED_ANCHORS).length} required sections, every link resolves`);
  }
  return problems.length === 0 ? 0 : 1;
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  process.exit(main());
}
