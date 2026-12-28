import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { describe, it } from 'node:test';

const ROOT = fileURLToPath(new URL('..', import.meta.url));
const PAGE = join(ROOT, 'src/content/docs/reference/audit-event-schema.mdx');
const PAGE_TEXT = readFileSync(PAGE, 'utf8');

// Read the schema straight from the repo, not the docs.
const SCHEMA = JSON.parse(readFileSync(new URL('../../../libs/jsonschema/audit/v2/event.schema.json', import.meta.url), 'utf8'));
// The published signal registry listing (internal/securitysignal keeps it
// equal to the registry in code).
const TAXONOMY = JSON.parse(readFileSync(new URL('../../../libs/jsonschema/audit/v1/signal-taxonomy.json', import.meta.url), 'utf8'));
const TYPES_PAGE_TEXT = readFileSync(join(ROOT, 'src/content/docs/reference/security-signal-types.mdx'), 'utf8');

describe('audit event schema page', () => {
  it('states the unknown-field rule', () => {
    assert.match(PAGE_TEXT, /receiver ignores fields it does not know/i);
  });

  it('names every signal.* field of the schema', () => {
    const signalProps = Object.keys(SCHEMA.properties.signal.properties);
    assert.ok(signalProps.length >= 8, 'the schema lost its signal object');
    for (const name of signalProps) {
      assert.ok(
        PAGE_TEXT.includes(`signal.${name}`),
        `the reference page does not mention signal.${name}`,
      );
    }
  });

  it('names the new context fields', () => {
    assert.ok(PAGE_TEXT.includes('actor.role'), 'the reference page does not mention actor.role');
    assert.ok(PAGE_TEXT.includes('correlation.conversation_id'), 'the reference page does not mention correlation.conversation_id');
    assert.ok(PAGE_TEXT.includes('target.release_id'), 'the reference page does not mention target.release_id');
  });

  it('states that approval and suspension are reserved sources no exporter emits', () => {
    // ADR-0058 E3.7c (#2379): approvals and suspensions reach a SIEM as
    // signals, never as their own sources.
    for (const text of [SCHEMA.properties.source.description, PAGE_TEXT]) {
      assert.match(text, /reserved sources that no exporter emits/);
      assert.ok(text.includes('tool.approval_rejected') && text.includes('resource.suspended'), 'the signals that carry approvals and suspensions are not named');
    }
    assert.doesNotMatch(SCHEMA.properties.details.description, /add theirs later/);
  });

  it('names delivery_seq and the checkpoint event', () => {
    assert.ok(PAGE_TEXT.includes('delivery_seq'), 'the reference page does not mention delivery_seq');
    assert.ok(PAGE_TEXT.includes('chain.checkpoint'), 'the reference page does not document chain.checkpoint');
  });
});

describe('security signal types page', () => {
  it('states the taxonomy version of the published listing', () => {
    assert.ok(TYPES_PAGE_TEXT.includes(`taxonomy version ${TAXONOMY.taxonomy_version}`), 'the types page does not state the listing version');
    assert.ok(PAGE_TEXT.includes(`taxonomy version ${TAXONOMY.taxonomy_version}`), 'the schema page does not state the listing version');
    assert.ok(PAGE_TEXT.includes('/reference/security-signal-types'), 'the schema page does not link the types page');
  });

  it('lists every registered type with its floor flag', () => {
    assert.ok(TAXONOMY.types.length >= 40, 'the listing lost its types');
    for (const type of TAXONOMY.types) {
      const row = TYPES_PAGE_TEXT.split('\n').find((line) => line.startsWith(`| \`${type.type}\` |`));
      assert.ok(row, `the types page does not list ${type.type}`);
      assert.ok(row.trimEnd().endsWith(type.floor ? '| yes |' : '| no |'), `${type.type}: the floor column disagrees with the listing`);
      for (const r of type.default_severity) {
        assert.ok(row.includes(`\`${r.severity}\``), `${type.type}: severity ${r.severity} is not on the page`);
      }
    }
  });

  it('names only libs/ paths that exist', () => {
    // A path ends at a file extension or a version directory; a trailing slash is a folder.
    const paths = [...PAGE_TEXT.matchAll(/libs\/[A-Za-z0-9_./-]+/g)].map((m) => m[0].replace(/[.,;:]+$/, ''));
    assert.ok(paths.length >= 4, 'the page names no libs/ path any more');
    for (const path of paths) {
      assert.ok(existsSync(new URL(`../../../${path}`, import.meta.url)), `the page names ${path}, which does not exist`);
    }
  });
});
