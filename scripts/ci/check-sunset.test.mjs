// node --test scripts/ci/check-sunset.test.mjs (run by no-binaries.yml)
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';

import {
  checkRecord,
  checkWaiver,
  dayNumber,
  decide,
  inspect,
  LEGACY_ITEMS,
  MIN_STABLE_MINORS,
  minorsAfter,
  parseConstants,
  REGISTRY,
  REPLACEMENT_MERGES,
  REPLACEMENT_RELEASE,
  REPLACEMENTS,
  stableVersion,
  utcDay,
} from './check-sunset.mjs';

const SELF = fileURLToPath(import.meta.url);
const REPO = path.resolve(path.dirname(SELF), '../..');
const ALL_LEGACY = LEGACY_ITEMS.map((i) => i.id);
const LANDED = LEGACY_ITEMS.filter((i) => i.landed).map((i) => i.id);
const BOTH = REPLACEMENTS.map((i) => i.id);

const state = (over) => ({
  replacementShippedOn: '',
  sunsetAfter: '',
  noticeWaivedBy: '',
  commitDay: '2026-12-01',
  legacyPresent: LANDED,
  legacyRemoved: [],
  replacementsPresent: [],
  minorsAfterReplacement: null,
  ...over,
});

/** Runs fn with Date.now and `new Date()` one year ahead, then restores Date. */
function aYearLater(fn) {
  const RealDate = globalThis.Date;
  const shift = 366 * 86_400_000;
  class Shifted extends RealDate {
    constructor(...args) {
      if (args.length === 0) super(RealDate.now() + shift);
      else super(...args);
    }
    static now() {
      return RealDate.now() + shift;
    }
  }
  globalThis.Date = Shifted;
  try {
    assert.ok(new Date().getUTCFullYear() > new RealDate().getUTCFullYear(), 'the clock did not move');
    return fn();
  } finally {
    globalThis.Date = RealDate;
  }
}

// ── Fixture repositories ─────────────────────────────────────────────────────

function repo() {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'sunset-'));
  const g = (args, env = {}) => execFileSync('git', args, { cwd: root, env: { ...process.env, ...env }, encoding: 'utf8' });
  g(['init', '-q', '-b', 'main']);
  g(['config', 'user.email', 'ci@example.invalid']);
  g(['config', 'user.name', 'ci']);
  g(['config', 'commit.gpgsign', 'false']);
  g(['config', 'tag.gpgsign', 'false']);
  const write = (rel, text) => {
    fs.mkdirSync(path.dirname(path.join(root, rel)), { recursive: true });
    fs.writeFileSync(path.join(root, rel), text);
  };
  const remove = (rel) => fs.rmSync(path.join(root, rel), { force: true });
  const commit = (day, tag) => {
    g(['add', '-A']);
    const date = `${day}T12:00:00+00:00`;
    g(['commit', '-q', '--allow-empty', '-m', `at ${day}`], { GIT_COMMITTER_DATE: date, GIT_AUTHOR_DATE: date });
    if (tag) g(['tag', tag]);
    return g(['rev-parse', 'HEAD']).trim();
  };
  return { root, write, remove, commit, cleanup: () => fs.rmSync(root, { recursive: true, force: true }) };
}

const registry = (shipped, sunset) =>
  `package adminaccess\n\nconst (\n\tReplacementShippedOn = "${shipped}"\n\tSunsetAfter          = "${sunset}"\n)\n`;
const PERMISSIONS = 'services/elitea-main/internal/adminaccess/permissions.go';
const LEGACY_NAMES = 'package adminaccess\n\nconst (\n\tRuntimePlugins = "runtime.plugins"\n\tConfigurationGovernance = "configuration.governance"\n)\n';
const INHERIT = 'services/elitea-main/internal/infra/legacyrbac/postgres.go';
const REPLACED = 'services/elitea-main/internal/adminaccess/replacements.go';
// The reason warning period of R3.8 (#2539), a legacy item since it landed.
const WARNING_PERIOD = 'services/elitea-main/internal/adminaccess/reason.go';
const WARNING_PERIOD_SOURCE = 'package adminaccess\n\nconst ReasonOptionalUntilSunset = true\n';
const REPLACEMENT_SOURCE =
  'package adminaccess\n\nconst (\n\tSealedSignInRoute = "/api/v2/auth/sealed"\n\tReasonMissingHeader = "Elitea-Reason-Missing"\n)\n';

// ── decide: the passing cases ────────────────────────────────────────────────

test('both constants empty, legacy items present: passes', () => {
  assert.deepEqual(decide(state()), []);
});

test('a date in the future with the legacy items present: passes', () => {
  assert.deepEqual(
    decide(state({ replacementShippedOn: '2027-01-01', sunsetAfter: '2027-04-01', replacementsPresent: BOTH, commitDay: '2027-02-01' })),
    [],
  );
});

test('legacy items present within the 14-day grace after the date: passes', () => {
  assert.deepEqual(decide(state({ replacementShippedOn: '2027-01-01', sunsetAfter: '2027-04-01', replacementsPresent: BOTH, commitDay: '2027-04-15' })), []);
});

test('a commit dated after the date with the legacy items gone and two minors since: passes', () => {
  assert.deepEqual(
    decide(state({ replacementShippedOn: '2027-01-01', sunsetAfter: '2027-04-01', replacementsPresent: BOTH, legacyPresent: [], legacyRemoved: LANDED, commitDay: '2027-04-02', minorsAfterReplacement: 2 })),
    [],
  );
});

// ── decide: the four failures ────────────────────────────────────────────────

test('case 1: shipped set with no sunset, less than 90 days, or sunset alone', () => {
  assert.match(decide(state({ replacementShippedOn: '2027-01-01', replacementsPresent: BOTH })).join(), /case 1: .*SunsetAfter is empty/);
  assert.match(decide(state({ replacementShippedOn: '2027-01-01', sunsetAfter: '2027-03-31', replacementsPresent: BOTH })).join(), /case 1: .*89 days/);
  assert.deepEqual(decide(state({ replacementShippedOn: '2027-01-01', sunsetAfter: '2027-04-01', replacementsPresent: BOTH })), []);
  assert.match(decide(state({ sunsetAfter: '2027-04-01' })).join(), /case 1: SunsetAfter is 2027-04-01 and ReplacementShippedOn is empty/);
  assert.match(decide(state({ sunsetAfter: '2027-02-30' })).join(), /not a YYYY-MM-DD date/);
});

test('case 2: both replacements in the code and no date', () => {
  assert.match(decide(state({ replacementsPresent: BOTH })).join(), /case 2: both replacements/);
  assert.deepEqual(decide(state({ replacementsPresent: BOTH.slice(0, 1) })), []);
});

test('case 3: legacy gone before the date, with no date, or before two stable minors', () => {
  const dated = { replacementShippedOn: '2027-01-01', sunsetAfter: '2027-04-01', replacementsPresent: BOTH, legacyPresent: [], legacyRemoved: LANDED };
  assert.match(decide(state({ ...dated, commitDay: '2027-03-31', minorsAfterReplacement: 3 })).join(), /case 3: .*before SunsetAfter/);
  assert.match(decide(state({ legacyPresent: [], legacyRemoved: LANDED, minorsAfterReplacement: 3 })).join(), /case 3: .*SunsetAfter is empty/);
  // One item removed early is a removal too, though the others are still there.
  assert.match(
    decide(state({ ...dated, legacyPresent: LANDED.slice(2), legacyRemoved: LANDED.slice(0, 2), commitDay: '2027-02-01', minorsAfterReplacement: 3 })).join(),
    /case 3: the legacy item\(s\) runtime\.plugins, configuration\.governance are gone .*before SunsetAfter/,
  );
  assert.match(decide(state({ ...dated, commitDay: '2027-05-01', minorsAfterReplacement: 1 })).join(), /case 3: .*1 stable minor/);
  assert.match(decide(state({ ...dated, commitDay: '2027-05-01', minorsAfterReplacement: null })).join(), /case 3: .*no stable release/);
});

test('case 4: a legacy item still there more than 14 days after the date', () => {
  const problems = decide(
    state({ replacementShippedOn: '2027-01-01', sunsetAfter: '2027-04-01', replacementsPresent: BOTH, legacyPresent: ['runtime.plugins'], commitDay: '2027-04-16' }),
  );
  assert.match(problems.join(), /case 4: .*15 days after SunsetAfter 2027-04-01.*runtime\.plugins.*one pull request/);
  // A partial removal past the grace still fails case 4 for what it keeps.
  const partial = decide(
    state({ replacementShippedOn: '2027-01-01', sunsetAfter: '2027-04-01', replacementsPresent: BOTH, legacyPresent: LANDED.slice(2), legacyRemoved: LANDED.slice(0, 2), commitDay: '2027-04-20', minorsAfterReplacement: 2 }),
  );
  assert.equal(partial.length, 1);
  assert.match(partial[0], /case 4: .*inherit token administration access/);
});

// ── Helpers ──────────────────────────────────────────────────────────────────

test('stable minors count distinct minors above the first release that ships both replacements', () => {
  const tags = [
    { tag: 'v7.6.0', hasReplacements: false },
    { tag: 'v7.7.0', hasReplacements: true },
    { tag: 'v7.7.1', hasReplacements: true },
    { tag: 'v7.8.0-nightly.20270101.1', hasReplacements: true },
    { tag: 'v7.8.0', hasReplacements: true },
  ];
  assert.equal(minorsAfter(tags), 1);
  assert.equal(minorsAfter([...tags, { tag: 'v8.0.0', hasReplacements: true }]), 2);
  assert.equal(minorsAfter(tags.slice(0, 1)), null);
});

test('dates: real days only, the committer day in UTC, constants parsed from Go', () => {
  assert.equal(dayNumber('2027-04-01') - dayNumber('2027-01-01'), 90);
  assert.ok(Number.isNaN(dayNumber('2027-02-29')));
  assert.equal(utcDay('2027-03-01T23:30:00-05:00'), '2027-03-02');
  assert.deepEqual(parseConstants(registry('2027-01-01', '2027-04-01')), { replacementShippedOn: '2027-01-01', sunsetAfter: '2027-04-01', noticeWaivedBy: '' });
  assert.equal(parseConstants(`${registry('2026-12-01', '2026-12-20')}const NoticeWaivedBy = "ADR-0059 amendment 2026-12-20"\n`).noticeWaivedBy, 'ADR-0059 amendment 2026-12-20');
  assert.throws(() => parseConstants('package adminaccess\n'), /does not declare ReplacementShippedOn/);
});

// ── inspect: reading a commit ────────────────────────────────────────────────

test('a commit with no registry predates the rule: inspect answers null', () => {
  const r = repo();
  try {
    r.write('README.md', 'x\n');
    const sha = r.commit('2026-01-01', 'v1.0.0');
    assert.equal(inspect(r.root, sha), null);
  } finally {
    r.cleanup();
  }
});

test('inspect reads the commit, not the working tree, and the tags reachable from it', () => {
  const r = repo();
  try {
    r.write(REGISTRY, registry('', ''));
    r.write(PERMISSIONS, LEGACY_NAMES);
    r.write(INHERIT, 'package legacyrbac\n\nconst (\n\tTokenAdminAccessInherit = "inherit"\n)\n');
    r.write(WARNING_PERIOD, WARNING_PERIOD_SOURCE);
    const before = r.commit('2026-12-01', 'v7.6.0');

    r.write(REPLACED, REPLACEMENT_SOURCE);
    r.write(REGISTRY, registry('2027-01-01', '2027-04-01'));
    r.commit('2027-01-01', 'v7.7.0');
    r.commit('2027-02-01', 'v7.8.0-nightly.20270201.1');
    r.commit('2027-02-02', 'v7.8.0');
    const ninetyDaysLater = r.commit('2027-04-10', 'v8.0.0');

    // The removal leaves a comment that quotes a name: that is not the item.
    r.write(PERMISSIONS, 'package adminaccess\n\n// Formerly "runtime.plugins" and "configuration.governance".\n');
    r.remove(INHERIT);
    r.remove(WARNING_PERIOD);
    const removal = r.commit('2027-04-11');
    // The working tree is not what is checked.
    r.write(PERMISSIONS, LEGACY_NAMES);

    const old = inspect(r.root, before);
    assert.deepEqual(old.legacyPresent, LANDED);
    assert.deepEqual(old.legacyRemoved, []);
    assert.deepEqual(old.replacementsPresent, []);
    assert.equal(old.commitDay, '2026-12-01');
    assert.deepEqual(decide(old), []);

    assert.deepEqual(inspect(r.root, ninetyDaysLater).replacementsPresent, BOTH);
    const gone = inspect(r.root, removal);
    assert.deepEqual(gone.legacyPresent, []);
    assert.deepEqual(gone.legacyRemoved, LANDED);
    assert.equal(gone.minorsAfterReplacement, 2);
    assert.deepEqual(decide(gone), []);

    // The real tree records its waiver in an upgrade note.
    assert.equal(inspect(REPO, 'HEAD', { minorsAfterReplacement: MIN_STABLE_MINORS }).waiverRecorded, true);

    // The same removal on a branch from v7.8.0 sees one minor only.
    r.remove(PERMISSIONS);
    execFileSync('git', ['checkout', '-q', '-b', 'early', 'v7.8.0'], { cwd: r.root });
    fs.rmSync(path.join(r.root, PERMISSIONS), { force: true });
    fs.rmSync(path.join(r.root, INHERIT), { force: true });
    fs.rmSync(path.join(r.root, WARNING_PERIOD), { force: true });
    const early = r.commit('2027-04-11');
    assert.equal(inspect(r.root, early).minorsAfterReplacement, 1);
    assert.match(decide(inspect(r.root, early)).join(), /case 3: .*1 stable minor/);
  } finally {
    r.cleanup();
  }
});

test('the real tree at HEAD finds every landed row and passes', () => {
  // The release floor reads the tags of the clone, which the repository gates
  // job does not fetch (shallow, no tags): state it here. The tag walk has its
  // own fixture-repository test above.
  const head = inspect(REPO, 'HEAD', { minorsAfterReplacement: MIN_STABLE_MINORS });
  assert.ok(head, `${REGISTRY} is in the tree`);
  assert.deepEqual(decide(head), []);
  // A replacement never leaves: a landed row that finds nothing is a pattern
  // that stopped matching.
  for (const item of REPLACEMENTS.filter((i) => i.landed && !i.removedWith)) {
    assert.ok(head.replacementsPresent.includes(item.id), `${item.id} (${item.story}) is landed and its pattern finds nothing`);
  }
  // Before the date no removal can be legitimate, so a landed legacy row
  // that finds nothing is a pattern that stopped matching too.
  if (head.sunsetAfter && dayNumber(head.commitDay) >= dayNumber(head.sunsetAfter)) return;
  for (const item of LEGACY_ITEMS.filter((i) => i.landed)) {
    assert.ok(head.legacyPresent.includes(item.id), `${item.id} (${item.story}) is landed and its pattern finds nothing: a rename would read as removal`);
  }
});

// ── The date of R3.15 (#2579) ────────────────────────────────────────────────

const realConstants = () => parseConstants(fs.readFileSync(path.join(REPO, REGISTRY), 'utf8'));
const isoDay = (n) => new Date(n * 86_400_000).toISOString().slice(0, 10);

test('the registry dates pass; a copy with a short notice fails unless the owner waiver names the amendment', () => {
  const source = fs.readFileSync(path.join(REPO, REGISTRY), 'utf8');
  const real = parseConstants(source);
  assert.match(real.replacementShippedOn, /^\d{4}-\d{2}-\d{2}$/, 'R3.15 set ReplacementShippedOn');
  const gap = dayNumber(real.sunsetAfter) - dayNumber(real.replacementShippedOn);
  assert.ok(gap >= 90 || real.noticeWaivedBy, 'a notice under 90 days needs NoticeWaivedBy');
  const present = { replacementsPresent: BOTH, commitDay: real.sunsetAfter };
  assert.deepEqual(decide(state({ ...real, ...present })), []);

  // Without the waiver the same dates fail case 1, as for everyone else.
  assert.match(decide(state({ ...real, noticeWaivedBy: '', ...present })).join(), new RegExp(`case 1: .*is ${gap} days after ReplacementShippedOn`));
  // With a copy that shortens the notice further, the waiver does not help
  // when it is malformed, dated outside the window, or SunsetAfter moves before the replacements.
  const waived = { ...real, ...present };
  assert.match(decide(state({ ...waived, noticeWaivedBy: 'owner said so' })).join(), /case 1: .*must read "ADR-0059 amendment/);
  assert.match(decide(state({ ...waived, noticeWaivedBy: 'ADR-0059 amendment 2027-06-01' })).join(), /case 1: .*outside ReplacementShippedOn/);
  assert.match(decide(state({ ...waived, noticeWaivedBy: 'ADR-0059 amendment 2026-02-30' })).join(), /case 1: .*not a date/);
  assert.match(decide(state({ ...waived, sunsetAfter: '2026-11-30' })).join(), /case 1: .*before ReplacementShippedOn/);
  assert.deepEqual(checkWaiver(real.noticeWaivedBy, real.replacementShippedOn, real.sunsetAfter), []);
  // A well-formed waiver that no upgrade note announces does not waive.
  assert.match(decide(state({ ...waived, waiverRecorded: false })).join(), /case 1: .*named by no upgrade note/);
  assert.deepEqual(decide(state({ ...waived, waiverRecorded: true })), []);
  // A waiver with no ReplacementShippedOn shortens nothing.
  assert.match(decide(state({ noticeWaivedBy: 'ADR-0059 amendment 2026-12-20' })).join(), /NoticeWaivedBy is set and ReplacementShippedOn is empty/);
});

test('the three upgrade notes of the removal and the upgrade page name the registry dates and the waiver', () => {
  const { replacementShippedOn, sunsetAfter, noticeWaivedBy } = realConstants();
  const dir = path.join(REPO, 'docs/upgrading');
  const pick = (issue) => fs.readdirSync(dir).filter((name) => new RegExp(`^${sunsetAfter}-${issue}-.+\\.md$`).test(name));
  const notes = [];
  for (const issue of ['2548', '2553', '2554']) {
    const found = pick(issue);
    assert.equal(found.length, 1, `one docs/upgrading/${sunsetAfter}-${issue}-<slug>.md, found ${found.join(', ') || 'none'}`);
    notes.push(found[0]);
    const note = fs.readFileSync(path.join(dir, found[0]), 'utf8');
    assert.match(note, /BREAKING CHANGE|breaking/i, `${found[0]} says the change is breaking`);
    assert.ok(note.includes(noticeWaivedBy), `${found[0]} names the waiver "${noticeWaivedBy}"`);
    // Every date in a note is a registry date.
    for (const [day] of note.matchAll(/\b\d{4}-\d{2}-\d{2}\b/g)) {
      assert.ok([replacementShippedOn, sunsetAfter, '2027-03-01'].includes(day), `${found[0]} names ${day}, which is not a registry date or the original sunset date`);
    }
  }
  const page = fs.readFileSync(path.join(REPO, 'apps/elitea-docs/src/content/docs/deployment/upgrade-administrative-roles.mdx'), 'utf8');
  const section = page.split(/^## /m).find((part) => part.startsWith('The sunset date\n')) ?? '';
  assert.ok(section.includes(sunsetAfter), 'the "The sunset date" section names SunsetAfter');
  for (const name of notes) assert.ok(section.includes(name), `the "The sunset date" section links ${name}`);
});

test('the record: real merge commits, and a release that is empty or a stable tag', () => {
  assert.equal(REPLACEMENT_MERGES.length, 2);
  for (const merge of REPLACEMENT_MERGES) assert.match(merge.sha, /^[0-9a-f]{40}$/, merge.story);
  assert.ok(REPLACEMENT_RELEASE === '' || stableVersion(REPLACEMENT_RELEASE), `REPLACEMENT_RELEASE ${REPLACEMENT_RELEASE} is not a stable tag`);
});

test('checkRecord: the merges are in the history, the later one is the shipped day, the release is a stable tag holding both', () => {
  const r = repo();
  try {
    r.write('a.txt', 'a\n');
    r.commit('2026-11-20', 'v7.10.0');
    r.write('reason.txt', 'r\n');
    const reason = r.commit('2026-11-26');
    r.write('sealed.txt', 's\n');
    const before = r.commit('2026-11-30', 'v7.11.0-nightly.20261130.1');
    // The sealed sign-in merges late in the evening west of UTC: the next UTC day.
    r.write('sealed.txt', 's2\n');
    execFileSync('git', ['add', '-A'], { cwd: r.root });
    const late = '2026-11-30T22:00:00-08:00';
    execFileSync('git', ['commit', '-q', '-m', 'late'], { cwd: r.root, env: { ...process.env, GIT_COMMITTER_DATE: late, GIT_AUTHOR_DATE: late } });
    const sealed = execFileSync('git', ['rev-parse', 'HEAD'], { cwd: r.root, encoding: 'utf8' }).trim();
    execFileSync('git', ['tag', 'v7.11.0-nightly.20261201.1'], { cwd: r.root });
    const head = r.commit('2026-12-02', 'v7.11.0');
    const merges = [
      { story: 'sealed', sha: sealed },
      { story: 'reason', sha: reason },
    ];

    assert.deepEqual(checkRecord(r.root, head, { shipped: '2026-12-01', merges, release: '' }), []);
    assert.deepEqual(checkRecord(r.root, head, { shipped: '2026-12-01', merges, release: 'v7.11.0' }), []);
    assert.deepEqual(checkRecord(r.root, head, { shipped: '', merges, release: 'nonsense' }), [], 'nothing to check before the date is set');
    assert.match(checkRecord(r.root, head, { shipped: '2026-11-30', merges, release: '' }).join(), /later merge of the replacements is dated 2026-12-01/);
    assert.match(checkRecord(r.root, head, { shipped: '2026-12-01', merges, release: 'v7.11.0-nightly.20261201.1' }).join(), /not a stable tag/);
    assert.match(checkRecord(r.root, head, { shipped: '2026-12-01', merges, release: 'v7.10.0' }).join(), /v7\.10\.0 does not contain the merge of sealed/);
    assert.match(checkRecord(r.root, head, { shipped: '2026-12-01', merges, release: 'v7.12.0' }).join(), /v7\.12\.0 does not exist/);
    assert.match(checkRecord(r.root, before, { shipped: '2026-12-01', merges, release: '' }).join(), /merge of sealed .* is not in the history/);
    const unknown = [{ story: 'gone', sha: 'f'.repeat(40) }, merges[1]];
    assert.match(checkRecord(r.root, head, { shipped: '2026-12-01', merges: unknown, release: '' }).join(), /merge of gone .* is not in the history/);
  } finally {
    r.cleanup();
  }
});

// ── No clock ─────────────────────────────────────────────────────────────────

test('the verdicts are the same with the system time moved one year forward', () => {
  const r = repo();
  try {
    r.write(REGISTRY, registry('2027-01-01', '2027-04-01'));
    r.write(PERMISSIONS, LEGACY_NAMES);
    r.write(REPLACED, REPLACEMENT_SOURCE);
    const sha = r.commit('2027-02-01', 'v7.7.0');
    const cases = () => [
      decide(state()),
      decide(state({ replacementShippedOn: '2027-01-01', sunsetAfter: '2027-04-01', replacementsPresent: BOTH, commitDay: '2027-04-16' })),
      decide(state({ legacyPresent: [], legacyRemoved: LANDED, minorsAfterReplacement: 3 })),
      inspect(r.root, sha),
      decide(inspect(r.root, sha)),
    ];
    const now = cases();
    assert.deepEqual(aYearLater(cases), now);
  } finally {
    r.cleanup();
  }
  const source = fs.readFileSync(path.join(path.dirname(SELF), 'check-sunset.mjs'), 'utf8');
  assert.doesNotMatch(source, /Date\.now\(|new Date\(\)/, 'check-sunset.mjs reads the clock');
});
