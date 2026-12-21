// node --test scripts/ci/sunset-reminder.test.mjs (run by no-binaries.yml)
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';

import { dayNumber, parseConstants, REGISTRY } from './check-sunset.mjs';
import { CREATOR, decide, MILESTONE, REMIND_DAYS, restClient, run, title } from './sunset-reminder.mjs';

const REPO = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');

function tree(sunsetAfter, { legacy = true } = {}) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'sunset-reminder-'));
  fs.mkdirSync(path.dirname(path.join(root, REGISTRY)), { recursive: true });
  fs.writeFileSync(
    path.join(root, REGISTRY),
    `package adminaccess\n\nconst (\n\tReplacementShippedOn = "${sunsetAfter ? '2027-01-01' : ''}"\n\tSunsetAfter = "${sunsetAfter}"\n)\n`,
  );
  if (legacy) {
    fs.writeFileSync(
      path.join(path.dirname(path.join(root, REGISTRY)), 'permissions.go'),
      'package adminaccess\n\nconst RuntimePlugins = "runtime.plugins"\n',
    );
  }
  return root;
}

/** A fake GitHub with one issue list; findTitles answers what create wrote. */
function fakeGitHub() {
  const issues = [];
  return {
    issues,
    async findTitles(wanted) {
      return issues.map((i) => i.title).filter((t) => t === wanted);
    },
    async create(issue) {
      issues.push(issue);
    },
  };
}

test('31 days before nothing; 30 days before one issue; a second run opens none', async () => {
  const root = tree('2027-04-01');
  try {
    const github = fakeGitHub();
    assert.equal((await run({ root, today: '2027-03-01', github })).open, false);
    assert.equal(github.issues.length, 0);

    assert.equal((await run({ root, today: '2027-03-02', github })).open, true);
    assert.equal(github.issues.length, 1);
    assert.equal(github.issues[0].title, title('2027-04-01'));
    assert.match(github.issues[0].body, /runtime\.plugins/);
    // In the ADR-0059 milestone, with the three removal stories linked.
    assert.equal(github.issues[0].milestone, MILESTONE);
    for (const story of ['#2548', '#2553', '#2554']) assert.ok(github.issues[0].body.includes(story), story);

    assert.equal((await run({ root, today: '2027-03-02', github })).open, false);
    assert.equal((await run({ root, today: '2027-03-20', github })).open, false);
    assert.equal(github.issues.length, 1);
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
});

test('no date set: nothing to remind of, and GitHub is not asked', async () => {
  const root = tree('');
  try {
    const github = {
      async findTitles() {
        throw new Error('asked');
      },
      async create() {
        throw new Error('created');
      },
    };
    assert.equal((await run({ root, today: '2027-03-02', github })).open, false);
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
});

test('the legacy items gone: nothing, and GitHub is not asked', async () => {
  const root = tree('2027-04-01', { legacy: false });
  try {
    const github = fakeGitHub();
    github.findTitles = async () => {
      throw new Error('asked');
    };
    const decision = await run({ root, today: '2027-03-20', github });
    assert.equal(decision.open, false);
    assert.match(decision.reason, /gone/);
    assert.equal(github.issues.length, 0);
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
});

test('the window: REMIND_DAYS before the date and after it, until an issue exists', () => {
  assert.equal(REMIND_DAYS, 30);
  assert.equal(decide({ today: '2027-04-20', sunsetAfter: '2027-04-01', existing: [] }).open, true);
  assert.equal(decide({ today: '2027-04-20', sunsetAfter: '2027-04-01', existing: [title('2027-04-01')] }).open, false);
  // An issue for an earlier date is not this date's issue.
  assert.equal(decide({ today: '2027-04-20', sunsetAfter: '2027-04-01', existing: [title('2027-03-01')] }).open, true);
  assert.throws(() => decide({ today: '2027-04-20', sunsetAfter: '2027-13-01', existing: [] }), /not a YYYY-MM-DD/);
});

test('the REST client lists the workflow\'s issues in any state, page by page, exact titles only', async () => {
  const calls = [];
  const wanted = title('2027-04-01');
  const filler = (n) => Array.from({ length: n }, (_, i) => ({ title: `other ${i}` }));
  const pages = [filler(100), [...filler(3), { title: `${wanted} (old)` }, { title: wanted, pull_request: {} }, { title: wanted }]];
  const fetchImpl = async (url, init) => {
    calls.push({ url, init });
    const json = url.includes('/issues?') ? pages[Number(new URL(url).searchParams.get('page')) - 1] : {};
    return { ok: true, json: async () => json, text: async () => '' };
  };
  const client = restClient({ token: 't', repository: 'o/r', fetchImpl });
  assert.deepEqual(await client.findTitles(wanted), [wanted]);
  assert.equal(calls.length, 2);
  const first = new URL(calls[0].url);
  assert.equal(first.pathname, '/repos/o/r/issues');
  assert.equal(first.searchParams.get('state'), 'all');
  assert.equal(first.searchParams.get('creator'), CREATOR);
  await client.create({ title: 'x', body: 'y' });
  assert.equal(calls[2].init.method, 'POST');
  assert.match(calls[2].url, /\/repos\/o\/r\/issues$/);
  assert.equal(calls[2].init.headers.authorization, 'Bearer t');
});

test('the date of the registry (#2579): 31 days before it nothing, 30 days before it one issue, then none', async () => {
  // The real date over a fixture tree that still holds a legacy item, so the
  // removal (which deletes them from the real tree) does not break this test.
  const { sunsetAfter } = parseConstants(fs.readFileSync(path.join(REPO, REGISTRY), 'utf8'));
  assert.ok(sunsetAfter, 'R3.15 set SunsetAfter');
  const root = tree(sunsetAfter);
  try {
    const before = (days) => new Date((dayNumber(sunsetAfter) - days) * 86_400_000).toISOString().slice(0, 10);
    const github = fakeGitHub();
    assert.equal((await run({ root, today: before(31), github })).open, false);
    assert.equal(github.issues.length, 0);
    assert.equal((await run({ root, today: before(30), github })).open, true);
    assert.equal((await run({ root, today: before(29), github })).open, false);
    assert.equal(github.issues.length, 1);
    assert.equal(github.issues[0].title, title(sunsetAfter));
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
});

test('the REST client files the issue in the milestone of that title, and without one when it is missing', async () => {
  const posted = [];
  const client = (milestones) =>
    restClient({
      token: 't',
      repository: 'o/r',
      fetchImpl: async (url, init = {}) => {
        if (init.method === 'POST') posted.push(JSON.parse(init.body));
        const json = url.includes('/milestones?') ? milestones : {};
        return { ok: true, json: async () => json, text: async () => '' };
      },
    });
  await client([{ number: 3, title: 'Other' }, { number: 4, title: MILESTONE }]).create({ title: 'x', body: 'y', milestone: MILESTONE });
  await client([{ number: 3, title: 'Other' }]).create({ title: 'x', body: 'y', milestone: MILESTONE });
  assert.deepEqual(posted, [
    { title: 'x', body: 'y', milestone: 4 },
    { title: 'x', body: 'y' },
  ]);
});

test('the real tree after the removal opens no reminder, whatever the day', async () => {
  const github = { findTitles: async () => [], create: async () => assert.fail('opened an issue') };
  for (const today of ['2026-12-19', '2026-12-20', '2027-03-01']) {
    const decision = await run({ root: REPO, today, github });
    assert.equal(decision.open, false);
    assert.match(decision.reason, /legacy items are gone/);
  }
});
