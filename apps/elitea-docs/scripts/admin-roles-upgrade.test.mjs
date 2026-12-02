/**
 * The administrator guide of ADR-0059 (story R3.14, issue 2545) must not go
 * stale or lose a part in silence:
 *
 * - the upgrade page, deployment/upgrade-administrative-roles.mdx, has one
 *   `## ` section for each behaviour change in the checked-in list
 *   (admin-roles-upgrade.anchors.json), each section links at least one
 *   upgrade note, and every note it links exists under docs/upgrading/;
 * - the page names no release: the changes span several, and the sunset is a
 *   date, not a version;
 * - the six role pages exist and say the two things the owner decided they
 *   must say;
 * - docs/client-feature-parity.md has the six rows of ADR-0059 decision 9,
 *   and the parity check passes.
 */
import assert from 'node:assert/strict';
import { existsSync, readdirSync, readFileSync } from 'node:fs';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';

import { checkParityTable, cells } from '../../../scripts/ci/check-client-feature-parity.mjs';

const REPO = new URL('../../../', import.meta.url);
const DOCS = new URL('../src/content/docs/', import.meta.url);
const UPGRADING = fileURLToPath(new URL('docs/upgrading/', REPO));
const PAGE = fileURLToPath(new URL('deployment/upgrade-administrative-roles.mdx', DOCS));
const ANCHORS = JSON.parse(readFileSync(new URL('admin-roles-upgrade.anchors.json', import.meta.url), 'utf8'));
const NOTE_LINK = /docs\/upgrading\/([^)\s#]+\.md)/g;

/** The behaviour changes of ADR-0059, Consequences, that the list must keep. */
const TOPICS = [
  'new token default',
  'native sessions',
  'reason headers',
  'locked built-in roles',
  'self-assignment',
  'subset rule for custom roles',
  'projects.settings.* for administrators',
  'navigation flag',
  'identity trust for the global administrator',
  'token scopes from a browser session',
  'tokens on critical actions',
  'initial administrators list',
  'legacy name deprecation',
  'sunset date',
];

/** A version or a release number: the page names none. */
const VERSION = /\bv\d+\.\d+|\b(?:release|version)\s+v?\d+|\b\d+\.\d+\.\d+\b/i;

/** The `## ` sections of an MDX page outside code fences: heading -> body. */
export function sections(text) {
  const out = new Map();
  let current;
  let fenced = false;
  for (const line of text.split('\n')) {
    if (/^\s*```/.test(line)) fenced = !fenced;
    const heading = !fenced && /^## (.+)$/.exec(line);
    if (heading) {
      current = heading[1].trim();
      out.set(current, '');
    } else if (current !== undefined) {
      out.set(current, `${out.get(current)}${line}\n`);
    }
  }
  return out;
}

/**
 * Checks the upgrade page against the anchor list. `noteExists` answers
 * whether docs/upgrading/<name> exists. Returns the failures, empty when the
 * page is complete.
 */
export function checkUpgradePage(text, anchors, noteExists) {
  const failures = [];
  const bySection = sections(text);
  for (const { topic, heading } of anchors) {
    const body = bySection.get(heading);
    if (body === undefined) {
      failures.push(`no section "## ${heading}" (${topic})`);
      continue;
    }
    if ([...body.matchAll(NOTE_LINK)].length === 0) failures.push(`"## ${heading}" links no upgrade note`);
  }
  for (const [, name] of text.matchAll(NOTE_LINK)) {
    if (!noteExists(name)) failures.push(`links docs/upgrading/${name}, which does not exist`);
  }
  const version = VERSION.exec(text);
  if (version) failures.push(`names a version or release: "${version[0]}"`);
  return failures;
}

const page = readFileSync(PAGE, 'utf8');
const noteExists = (name) => existsSync(`${UPGRADING}${name}`);

describe('the administrative roles upgrade page (ADR-0059 R3.14)', () => {
  it('the anchor list keeps every behaviour change of the Consequences section', () => {
    assert.deepEqual(
      ANCHORS.map((anchor) => anchor.topic),
      TOPICS,
    );
    assert.equal(new Set(ANCHORS.map((anchor) => anchor.heading)).size, ANCHORS.length, 'a heading is listed twice');
  });

  it('has a section for each anchor, each with an upgrade note that exists, and names no release', () => {
    assert.deepEqual(checkUpgradePage(page, ANCHORS, noteExists), []);
  });

  it('fails when a section of the list is missing', () => {
    for (const { heading } of ANCHORS) {
      const without = page.replace(`\n## ${heading}\n`, `\n## Something else\n`);
      const failures = checkUpgradePage(without, ANCHORS, noteExists);
      assert.ok(
        failures.some((failure) => failure.startsWith(`no section "## ${heading}"`)),
        `removing "${heading}" went unnoticed`,
      );
    }
  });

  it('fails on a version, and on a link to a note that does not exist', () => {
    for (const sentence of ['It ends in release 2.4.', 'Fixed in release 12.', 'See version 3.', 'Since v1.2.', 'Since 1.2.3.']) {
      const versioned = `${page}\n${sentence}\n`;
      assert.ok(checkUpgradePage(versioned, ANCHORS, noteExists).some((f) => f.startsWith('names a version')), sentence);
    }
    const broken = `${page}\n[x](https://github.com/elitea-ng/elitea-platform/blob/main/docs/upgrading/2000-01-01-1-none.md)\n`;
    assert.ok(checkUpgradePage(broken, ANCHORS, noteExists).some((f) => f.includes('2000-01-01-1-none.md')));
  });

  it('names the sunset date of the registry', () => {
    // #2579 set SunsetAfter; the page names that date, not "to be set".
    const registry = readFileSync(fileURLToPath(new URL('services/elitea-main/internal/adminaccess/registry.go', REPO)), 'utf8');
    const sunsetAfter = /\bSunsetAfter\s*=\s*"(\d{4}-\d{2}-\d{2})"/.exec(registry)?.[1];
    assert.ok(sunsetAfter, 'registry.go sets SunsetAfter');
    const sunset = sections(page).get('The sunset date') ?? '';
    assert.ok(sunset.includes(sunsetAfter), `"## The sunset date" names ${sunsetAfter}`);
    assert.doesNotMatch(sunset, /\bto be set\b/);
  });

  it('lists every ADR-0059 upgrade note in its table', () => {
    // The page says it lists every note of the programme: a new note whose
    // title names ADR-0059 needs its row.
    const linked = new Set([...page.matchAll(NOTE_LINK)].map((m) => m[1]));
    const missing = readdirSync(UPGRADING)
      .filter((name) => /^\d{4}-\d{2}-\d{2}-\d+-.+\.md$/.test(name) && !/-2545-/.test(name))
      .filter((name) => /\bADR-0059\b/.test(readFileSync(`${UPGRADING}${name}`, 'utf8').split('\n')[0]))
      .filter((name) => !linked.has(name));
    assert.deepEqual(missing, [], 'add a row to "Every upgrade note of the programme"');
  });

  it('has its own upgrade note, which points at the page', () => {
    const notes = readdirSync(UPGRADING).filter((name) => /^\d{4}-\d{2}-\d{2}-2545-administrative-roles-upgrade-guide\.md$/.test(name));
    assert.equal(notes.length, 1, `one docs/upgrading/<date>-2545-administrative-roles-upgrade-guide.md, found ${notes.join(', ') || 'none'}`);
    assert.match(readFileSync(`${UPGRADING}${notes[0]}`, 'utf8'), /deployment\/upgrade-administrative-roles/);
  });
});

describe('the role pages (ADR-0059 R3.14)', () => {
  const ROLES = ['global-administrator', 'platform-administrator', 'llm-manager', 'project-administrator', 'security-auditor', 'emergency-access'];
  const read = (slug) => readFileSync(new URL(`admin/roles/${slug}.mdx`, DOCS), 'utf8');

  it('has one page per built-in role, each saying what it can do, what it cannot and how to assign it', () => {
    for (const slug of ROLES) {
      const headings = [...sections(read(slug)).keys()];
      for (const heading of ['What it can do', 'What it cannot do', 'How to assign it']) {
        assert.ok(headings.includes(heading), `admin/roles/${slug}: no "## ${heading}"`);
      }
    }
  });

  it('the auditor page says that per-user activity is personal data', () => {
    assert.match(read('security-auditor'), /per-user activity[^.]*\. That is personal data/);
  });

  it('the project administrator page says the second account is detected by the signal, not prevented', () => {
    const text = read('project-administrator');
    assert.match(text, /two project administrators adding each other/);
    assert.match(text, /`access\.admin_membership_granted` detects it and does not prevent it/);
  });

  it('the break-glass page links the drill runbook', () => {
    const text = readFileSync(new URL('admin/break-glass.mdx', DOCS), 'utf8');
    assert.match(sections(text).get('For operators') ?? '', /\/deployment\/break-glass-runbook#quarterly-drill/);
  });
});

describe('the parity rows of ADR-0059 decision 9', () => {
  const PARITY = fileURLToPath(new URL('docs/client-feature-parity.md', REPO));
  const FEATURES = [
    'Admin console with areas and a home per role (ADR-0059)',
    'Administration role assignment and the Access page (ADR-0059)',
    'Break-glass request, approval and review (ADR-0059)',
    'Sealed break-glass sign-in (ADR-0059)',
    'Token administration scopes (ADR-0059)',
    'Administration rights of a native session (ADR-0059)',
  ];

  it('has the six rows, each with a status for web, desktop and mobile, and the table passes its check', () => {
    const markdown = readFileSync(PARITY, 'utf8');
    const result = checkParityTable(markdown);
    assert.deepEqual(result.failures, []);
    const rows = markdown.split('\n').filter((line) => line.startsWith('| ')).map(cells);
    for (const feature of FEATURES) {
      const row = rows.find((r) => r[0] === feature);
      assert.ok(row, `no parity row "${feature}"`);
      assert.equal(row.length, 5, `"${feature}" has ${row.length} cells`);
    }
  });
});
