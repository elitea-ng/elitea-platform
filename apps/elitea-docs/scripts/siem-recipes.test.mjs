/**
 * The SIEM recipe pages (ADR-0058 E4.10, issue 2397; E4.12, issue 2399).
 *
 * - The Splunk page has both product sections, each with its ack mode.
 * - Every recipe page has a detection (a saved search, a query, a monitor or
 *   a rule) for every main signal type: every type of the published
 *   registry listing whose default severity is high or critical, and every
 *   floor type. The list is read from the listing, so a new main type cannot
 *   ship without a detection on each page.
 * - Every page carries at least one `recipe-config` block, the settings CI
 *   loads as a sink entry (services/elitea-main/internal/auditexport
 *   recipe_*_test.go).
 */
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';

const SIEM = new URL('../src/content/docs/integrations/siem/', import.meta.url);
const TAXONOMY = JSON.parse(readFileSync(new URL('../../../libs/jsonschema/audit/v1/signal-taxonomy.json', import.meta.url), 'utf8'));

const PAGES = ['splunk', 'elastic', 'datadog', 'google-secops'];
const read = (name) => readFileSync(fileURLToPath(new URL(`${name}.mdx`, SIEM)), 'utf8');

const MAIN_TYPES = TAXONOMY.types
  .filter((t) => t.floor || t.default_severity.some((d) => d.severity === 'high' || d.severity === 'critical'))
  .map((t) => t.type);

// A detection of a type: the type quoted as a search term, the form each
// page's table or rule uses (signal.type="x", : "x", :"x", rule_name = "x").
const hasDetection = (text, type) => new RegExp(`(signal\\.type|rule_name)\\s*[:=]+\\s*"${type.replace(/\./g, '\\.')}"`).test(text);

/** The body of a level-2 section, up to the next level-2 heading. */
const section = (text, heading) => {
  const start = text.indexOf(`\n## ${heading}\n`);
  if (start < 0) return null;
  const rest = text.slice(start + heading.length + 5);
  const end = rest.search(/\n## /);
  return end < 0 ? rest : rest.slice(0, end);
};

describe('SIEM recipe pages', () => {
  it('the registry listing has main types', () => {
    assert.ok(MAIN_TYPES.length >= 20, `only ${MAIN_TYPES.length} main types`);
    assert.ok(MAIN_TYPES.includes('platform.sink_changed'), 'a floor type is missing from the main types');
  });

  it('the Splunk page has a Splunk Enterprise section with ack: required', () => {
    const body = section(read('splunk'), 'Splunk Enterprise');
    assert.ok(body, 'no "## Splunk Enterprise" section');
    assert.match(body, /```yaml recipe-config/);
    assert.match(body, /ack: required/);
  });

  it('the Splunk page has a Splunk Cloud Platform section with ack: off', () => {
    const body = section(read('splunk'), 'Splunk Cloud Platform');
    assert.ok(body, 'no "## Splunk Cloud Platform" section');
    assert.match(body, /```yaml recipe-config/);
    assert.match(body, /ack: "off"/);
  });

  it('the Splunk page has a chain.checkpoint gap search', () => {
    assert.match(read('splunk'), /event_type="chain\.checkpoint"/);
  });

  for (const page of PAGES) {
    it(`${page} has a recipe-config block`, () => {
      assert.match(read(page), /^```yaml recipe-config/m);
    });

    it(`${page} has a detection for every main signal type`, () => {
      const text = read(page);
      const missing = MAIN_TYPES.filter((type) => !hasDetection(text, type));
      assert.deepEqual(missing, [], `${page}.mdx has no detection for these main signal types`);
    });
  }
});
