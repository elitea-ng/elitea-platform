/**
 * The SIEM recipe pages (ADR-0058 E4.10, issue 2397; E4.12, issue 2399;
 * E4.11, issue 2398).
 *
 * - The Splunk page has both product sections, each with its ack mode.
 * - Every recipe page has a detection (a saved search, a query, a monitor or
 *   a rule) for every main signal type: every type of the published
 *   registry listing whose default severity is high or critical, and every
 *   floor type. The list is read from the listing, so a new main type cannot
 *   ship without a detection on each page.
 * - The Microsoft Sentinel page has an analytic rule for every main signal
 *   type on each of its two paths: the Logs Ingestion API section (the
 *   custom table, signal.type) and the syslog CEF section
 *   (CommonSecurityLog, Activity).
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

const PAGES = ['splunk', 'elastic', 'datadog', 'google-secops', 'microsoft-sentinel'];
const read = (name) => readFileSync(fileURLToPath(new URL(`${name}.mdx`, SIEM)), 'utf8');

const MAIN_TYPES = TAXONOMY.types
  .filter((t) => t.floor || t.default_severity.some((d) => d.severity === 'high' || d.severity === 'critical'))
  .map((t) => t.type);

const quoted = (type) => type.replace(/\./g, '\\.');

// A detection of a type: the type quoted as a search term, the form each
// page's table or rule uses (signal.type="x", : "x", :"x", rule_name = "x",
// tostring(signal.type) == "x").
const hasDetection = (text, type) => new RegExp(`(signal\\.type\\)?|rule_name)\\s*[:=]+\\s*"${quoted(type)}"`).test(text);

// A Sentinel analytic rule of a type on each path: over the custom table
// by signal.type, and over CommonSecurityLog by Activity (the CEF Name).
const hasTableRule = (text, type) => new RegExp(`EliteaAudit_CL \\| where tostring\\(signal\\.type\\) == "${quoted(type)}"`).test(text);
const hasCEFRule = (text, type) =>
  new RegExp(`CommonSecurityLog \\| where DeviceVendor == "Elitea" and DeviceProduct == "Elitea AI" and Activity == "${quoted(type)}"`).test(text);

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

  it('the Sentinel page has a Logs Ingestion API section and a syslog CEF section, each with its recipe-config block', () => {
    const text = read('microsoft-sentinel');
    for (const heading of ['The Logs Ingestion API', 'Syslog CEF through the Azure Monitor Agent']) {
      const body = section(text, heading);
      assert.ok(body, `no "## ${heading}" section`);
      assert.match(body, /```yaml recipe-config/);
    }
    assert.match(section(text, 'Syslog CEF through the Azure Monitor Agent'), /best effort/i);
  });

  it('the Sentinel page has an analytic rule for every main signal type on the Logs Ingestion API path', () => {
    const body = section(read('microsoft-sentinel'), 'The Logs Ingestion API');
    const missing = MAIN_TYPES.filter((type) => !hasTableRule(body, type));
    assert.deepEqual(missing, [], 'the Logs Ingestion API section has no analytic rule for these main signal types');
  });

  it('the Sentinel page has an analytic rule for every main signal type on the syslog CEF path', () => {
    const body = section(read('microsoft-sentinel'), 'Syslog CEF through the Azure Monitor Agent');
    const missing = MAIN_TYPES.filter((type) => !hasCEFRule(body, type));
    assert.deepEqual(missing, [], 'the syslog CEF section has no analytic rule for these main signal types');
  });

  it('the Sentinel page states the limits of the Logs Ingestion API and keeps maxBatchBytes below 1 MB', () => {
    const body = section(read('microsoft-sentinel'), 'The Logs Ingestion API');
    for (const limit of [/1 MB per call/, /64 KB/, /12 000 requests per minute/, /Retry-After/]) assert.match(body, limit);
    const bytes = Number(/maxBatchBytes: (\d+)/.exec(body)?.[1]);
    assert.ok(bytes > 0 && bytes < 1_000_000, `maxBatchBytes ${bytes} is not below 1 MB`);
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
