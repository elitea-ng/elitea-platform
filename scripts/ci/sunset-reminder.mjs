#!/usr/bin/env node
// The sunset reminder of ADR-0059 decision 2 (story R0.14b, #2590).
//
// From REMIND_DAYS before SunsetAfter on, the daily run of
// .github/workflows/sunset-reminder.yml opens ONE tracking issue for the
// removal of the legacy items, so nobody meets case 4 of
// scripts/ci/check-sunset.mjs by surprise. Unlike the check, it reads the
// clock; it gates nothing.
//
// Idempotent: the issue title holds the date, and the run lists the issues
// this workflow opened (REST, any state; not the search API, which is
// eventually consistent) for that exact title first. A second run opens none,
// and one closed by hand is not reopened. A new date (a later R3.15 edit) is a
// new title, so it gets its own issue. The workflow's concurrency group runs
// one reminder at a time. Once the legacy items are gone it does nothing.
//
//   GITHUB_TOKEN=... GITHUB_REPOSITORY=owner/name node scripts/ci/sunset-reminder.mjs [--today YYYY-MM-DD]

import fs from 'node:fs';
import path from 'node:path';
import process from 'node:process';
import { fileURLToPath } from 'node:url';

import { dayNumber, foundOnDisk, LEGACY_ITEMS, parseConstants, REGISTRY } from './check-sunset.mjs';

export const REMIND_DAYS = 30;
/** The login of the workflow token, the author of the issue. */
export const CREATOR = 'github-actions[bot]';
/**
 * The milestone the issue is filed in, by title (ADR-0059's). The REST client
 * resolves it to its number when it creates the issue, and files the issue
 * without a milestone when no milestone has this title, rather than failing.
 */
export const MILESTONE = 'Administrative roles, break-glass and persona console (ADR-0059)';

export const title = (sunsetAfter) => `Sunset on ${sunsetAfter}: remove the legacy administration items (ADR-0059)`;

export function body(sunsetAfter) {
  return [
    `The sunset date of ADR-0059 decision 2 is **${sunsetAfter}** (\`SunsetAfter\` in \`${REGISTRY}\`).`,
    '',
    'On that date the removal may merge, and from 14 days after it `scripts/ci/check-sunset.mjs` fails every pull request that still holds a legacy item:',
    '',
    '- the permission names `runtime.plugins` and `configuration.governance` (R4.2, #2548),',
    '- `inherit` token administration access (R4.7, #2553),',
    '- the reason warning period: requests without a reason (R4.8, #2554).',
    '',
    'One branch, one `feat!` pull request. Opened by `.github/workflows/sunset-reminder.yml`.',
  ].join('\n');
}

/**
 * What to do today. `existing` is the list of issue titles that already
 * carry this date's title. Answers { open: boolean, reason }.
 */
export function decide({ today, sunsetAfter, existing, legacyPresent = true }) {
  if (!sunsetAfter) return { open: false, reason: 'SunsetAfter is empty: no date to remind of' };
  if (!legacyPresent) return { open: false, reason: 'the legacy items are gone: the removal has merged' };
  const due = dayNumber(sunsetAfter);
  const now = dayNumber(today);
  if (Number.isNaN(due)) throw new Error(`SunsetAfter "${sunsetAfter}" is not a YYYY-MM-DD date`);
  if (Number.isNaN(now)) throw new Error(`today "${today}" is not a YYYY-MM-DD date`);
  const left = due - now;
  if (left > REMIND_DAYS) return { open: false, reason: `${left} days before ${sunsetAfter}; the reminder opens ${REMIND_DAYS} days before` };
  if (existing.includes(title(sunsetAfter))) return { open: false, reason: `the issue "${title(sunsetAfter)}" exists` };
  return { open: true, reason: `${left} days before ${sunsetAfter} and no issue yet` };
}

/**
 * One run: read the date, ask `github` for the issues of the title, open one
 * when decide() says so. `github` is { findTitles(title) -> [titles], create({title, body}) }.
 */
export async function run({ root, today, github }) {
  const { sunsetAfter } = parseConstants(fs.readFileSync(path.join(root, REGISTRY), 'utf8'));
  const legacyPresent = LEGACY_ITEMS.some((item) => item.landed && foundOnDisk(root, item));
  const asks = sunsetAfter && legacyPresent;
  const existing = asks ? await github.findTitles(title(sunsetAfter)) : [];
  const decision = decide({ today, sunsetAfter, existing, legacyPresent });
  if (decision.open) await github.create({ title: title(sunsetAfter), body: body(sunsetAfter), milestone: MILESTONE });
  return decision;
}

/**
 * The REST client of the workflow. findTitles lists the issues the workflow
 * token opened (creator github-actions[bot], any state), page by page, and
 * keeps the exact title.
 */
export function restClient({ token, repository, fetchImpl = fetch }) {
  const api = 'https://api.github.com';
  const headers = { authorization: `Bearer ${token}`, accept: 'application/vnd.github+json', 'x-github-api-version': '2022-11-28' };
  const call = async (url, init = {}) => {
    const res = await fetchImpl(url, { ...init, headers: { ...headers, ...(init.headers || {}) } });
    if (!res.ok) throw new Error(`${init.method || 'GET'} ${url}: ${res.status} ${await res.text()}`);
    return res.json();
  };
  return {
    async findTitles(wanted) {
      const titles = [];
      for (let page = 1; ; page++) {
        const creator = encodeURIComponent(CREATOR);
        const items = await call(`${api}/repos/${repository}/issues?state=all&creator=${creator}&per_page=100&page=${page}`);
        for (const item of items) if (!item.pull_request && item.title === wanted) titles.push(item.title);
        if (items.length < 100 || titles.length) return titles;
      }
    },
    async create({ milestone, ...issue }) {
      if (milestone) {
        const milestones = await call(`${api}/repos/${repository}/milestones?state=all&per_page=100`);
        const found = milestones.find((m) => m.title === milestone);
        if (found) issue.milestone = found.number;
        else console.log(`::warning::sunset reminder: no milestone "${milestone}"; the issue is opened without one`);
      }
      await call(`${api}/repos/${repository}/issues`, { method: 'POST', body: JSON.stringify(issue), headers: { 'content-type': 'application/json' } });
    },
  };
}

const isMain = process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url);
if (isMain) {
  const i = process.argv.indexOf('--today');
  const today = i >= 0 ? process.argv[i + 1] : new Date().toISOString().slice(0, 10);
  const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');
  const { GITHUB_TOKEN: token, GITHUB_REPOSITORY: repository } = process.env;
  if (!token || !repository) {
    console.log('::error::sunset reminder: GITHUB_TOKEN and GITHUB_REPOSITORY are required');
    process.exit(1);
  }
  const decision = await run({ root, today, github: restClient({ token, repository }) });
  console.log(`sunset reminder (${today}): ${decision.open ? 'opened the issue' : 'nothing to do'}: ${decision.reason}`);
}
