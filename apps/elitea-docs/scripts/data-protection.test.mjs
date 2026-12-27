/**
 * The data protection page (ADR-0058 decision 7, E0.13, issue 2340) is read
 * by privacy officers. It must not fall behind the export envelope or the
 * erasure exceptions:
 *
 * - every property of libs/jsonschema/audit/v2/event.schema.json marked
 *   `"x-personal": true` has a row in the page's field table. The list is
 *   read from the schema, never from a second copy here;
 * - the page has the section that states the limit of the pseudonymous mode
 *   and names its join keys;
 * - the page links the erasure and standing exceptions page, and every
 *   store of decision 7 is both on that page (a table row) and in the
 *   page's own headline list;
 * - it states that a legal hold wins over erasure, the weekly epoch of the
 *   platform partition, the two-party excerpt opt-in and the sign-in notice
 *   with its default sentence (read from the Go constant).
 */
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';

import { STORES } from './erasure-stores.mjs';

const read = (relative) => readFileSync(fileURLToPath(new URL(relative, import.meta.url)), 'utf8');

const PAGE = read('../src/content/docs/console/enterprise-controls/data-protection.mdx');
const EXCEPTIONS_PAGE = read('../src/content/docs/console/enterprise-controls/erasure-and-standing-exceptions.mdx');
const SCHEMA = JSON.parse(read('../../../libs/jsonschema/audit/v2/event.schema.json'));
const DISCLOSURE_GO = read('../../../services/elitea-main/internal/platformconfig/securitysignals.go');

const EXCEPTIONS_LINK = '/console/enterprise-controls/erasure-and-standing-exceptions';
const PSEUDONYMOUS_LIMIT_HEADING = '## What pseudonymous mode does not protect';

/**
 * The envelope paths of the properties marked `"x-personal": true`.
 *
 * The walk follows the event's shape: properties nest, a `$ref` into
 * `$defs` is followed (so `details.elevation.user_id` is found under its
 * envelope path), and allOf/anyOf/oneOf/if/then/else and array items add no
 * path segment. `$defs` is reached only through a `$ref`. The Go test
 * services/elitea-main/internal/auditexport/signal_schema_test.go walks the
 * schema the same way to decide which properties must carry the marker.
 */
export function personalPaths(schema) {
  const defs = schema.$defs ?? {};
  const found = new Set();
  const walk = (node, path, depth) => {
    if (!node || typeof node !== 'object' || Array.isArray(node)) return;
    if (depth > 32) throw new Error(`the schema walk at "${path}" is too deep: a $ref cycle?`);
    if (typeof node.$ref === 'string') {
      const name = node.$ref.startsWith('#/$defs/') ? node.$ref.slice('#/$defs/'.length) : undefined;
      if (!name || !defs[name]) throw new Error(`${path}: unresolved $ref ${node.$ref}`);
      walk(defs[name], path, depth + 1);
    }
    for (const [name, child] of Object.entries(node.properties ?? {})) {
      const childPath = path ? `${path}.${name}` : name;
      if (child && child['x-personal'] === true) found.add(childPath);
      walk(child, childPath, depth + 1);
    }
    for (const key of ['items', 'if', 'then', 'else', 'not']) walk(node[key], path, depth + 1);
    for (const key of ['allOf', 'anyOf', 'oneOf']) for (const child of node[key] ?? []) walk(child, path, depth + 1);
  };
  walk(schema, '', 0);
  return [...found].sort();
}

/** The first cells of the page's field table, as written (`path` in backticks). */
const tableFields = (page) =>
  page
    .split('\n')
    .filter((line) => line.startsWith('| `'))
    .map((line) => line.split(' | ')[0].replace(/^\| /, ''));

/** The text of one `## ` section, up to the next `## ` heading. */
const section = (page, heading) => {
  const start = page.indexOf(`${heading}\n`);
  if (start === -1) return undefined;
  const next = page.indexOf('\n## ', start + heading.length);
  return page.slice(start, next === -1 ? undefined : next);
};

describe('data protection page: personal fields', () => {
  const paths = personalPaths(SCHEMA);

  it('reads a real list of personal fields from the schema', () => {
    assert.ok(paths.length >= 10, `only ${paths.length} properties are marked personal: did the walk stop following $ref?`);
    for (const path of ['actor.id', 'actor.email', 'actor.chain', 'signal.provenance.author', 'details.elevation.user_id']) {
      assert.ok(paths.includes(path), `${path} is not marked personal in the schema`);
    }
  });

  for (const path of paths) {
    it(`lists ${path} with the control that limits it`, () => {
      const fields = tableFields(PAGE);
      assert.ok(fields.includes(`\`${path}\``), `the field table has no row for ${path}, which the schema marks personal`);
      const row = PAGE.split('\n').find((line) => line.startsWith(`| \`${path}\` | `));
      const cells = row.split(' | ');
      assert.equal(cells.length, 3, `${path}: the row does not have the three columns`);
      assert.ok(cells[2].replace(/ \|$/, '').trim().length > 10, `${path}: the row does not say what limits the field`);
    });
  }

  it('fails a page that misses a personal field (the check itself)', () => {
    const [first] = paths;
    const without = PAGE.split('\n').filter((line) => !line.startsWith(`| \`${first}\` | `)).join('\n');
    assert.ok(!tableFields(without).includes(`\`${first}\``));
  });

  it('lists no field the schema does not mark', () => {
    const extra = tableFields(PAGE).filter((field) => !paths.includes(field.replace(/`/g, '')));
    assert.deepEqual(extra, [], 'a row names a field that is not marked x-personal in the schema');
  });
});

describe('data protection page: the pseudonymous mode limit', () => {
  it('has the section that states the limit', () => {
    const limit = section(PAGE, PSEUDONYMOUS_LIMIT_HEADING);
    assert.ok(limit, `the page has no "${PSEUDONYMOUS_LIMIT_HEADING}" section`);
    for (const key of ['`event_id`', '`chain.hash`', '`correlation.correlation_id`', '`correlation.conversation_id`', '`signal.folded`']) {
      assert.ok(limit.includes(key), `the limit section does not name the join key ${key}`);
    }
    assert.match(limit, /protects only against a receiver that has no identified source of the same deployment/);
  });

  it('states the default identity mode and how to change it', () => {
    assert.match(PAGE, /A platform sink is `identified` by default\./);
    assert.ok(PAGE.includes('`default_identity_mode`') && PAGE.includes('main.securitySignals.defaultIdentityMode'));
  });
});

describe('data protection page: erasure exceptions', () => {
  it('links the erasure and standing exceptions page', () => {
    assert.ok(PAGE.includes(`](${EXCEPTIONS_LINK})`), `the page does not link ${EXCEPTIONS_LINK}`);
  });

  for (const store of STORES) {
    it(`covers ${store} on the linked page and in its own list`, () => {
      const linkedRow = EXCEPTIONS_PAGE.split('\n').find((line) => line.startsWith('| ') && line.split(' | ')[0].includes(store));
      assert.ok(linkedRow, `the linked page has no row for ${store}`);
      const erasure = section(PAGE, '## Erasure and its standing exceptions');
      assert.ok(erasure, 'the page has no erasure section');
      assert.ok(erasure.includes(store), `the page's headline list does not name ${store}`);
    });
  }

  it('says copies at sinks are the controller\'s to erase', () => {
    assert.match(PAGE, /Copies that an export sink already received are the controller's to erase\./);
  });
});

describe('data protection page: holds, excerpts and the notice', () => {
  it('says a legal hold wins over erasure, and what a user hold on the platform partition keeps', () => {
    assert.match(PAGE, /A legal hold wins over erasure\./);
    assert.match(PAGE, /platform partition[^.]*also keeps the signals of every other person in that weekly epoch/);
  });

  it('says the two-party excerpt opt-in is one person with one administrator', () => {
    assert.match(PAGE, /In a deployment with one administrator, both are the same person/);
  });

  it('shows the default sign-in notice that the code ships', () => {
    const constant = DISCLOSURE_GO.match(/const DefaultSecurityDisclosureText = "([^"]+)"/);
    assert.ok(constant, 'platformconfig.DefaultSecurityDisclosureText was not found');
    assert.ok(PAGE.includes(`> ${constant[1]}`), 'the page does not quote the default sentence');
    assert.match(PAGE, /`disclosure_text`/);
    assert.match(PAGE, /at most 500 characters/);
  });
});
