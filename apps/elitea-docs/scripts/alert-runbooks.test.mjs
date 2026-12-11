/**
 * Every alert that names a runbook names its section of it (ADR-0058
 * decision 9 and section 11, stories E0.11b, E0.17, E1.10b, E3.8, E3.12 and
 * E8.17, issues 2637, 2643, 2650, 2380, 2386 and 2455): each alert of the chart templates in
 * RULE_FILES carries a runbook_url annotation that points into its runbook
 * page, and the anchor it names is a heading of that page. An alert added
 * without a runbook section, or a heading renamed under an alert, fails here,
 * before an operator follows a dead link. Every PrometheusRule template under
 * deploy/helm/elitea/templates/ that declares a runbook_url must be listed in
 * RULE_FILES, so a new rule file cannot skip this test.
 *
 * The anchor is the heading's slug as Starlight builds it (github-slugger:
 * lower case, spaces to hyphens, punctuation dropped). check-dist.mjs checks
 * the built anchors of the links between pages; this test checks the link
 * that lives in the chart, which the docs build never sees.
 */
import assert from 'node:assert/strict';
import { readdirSync, readFileSync } from 'node:fs';
import { describe, it } from 'node:test';

const REPO = new URL('../../../', import.meta.url);
const RUNBOOK_SLUG = 'deployment/security-signals-runbook';
const OPERATIONS_SLUG = 'deployment/operations-alerts-runbook';
/** Every chart template whose alerts carry a runbook_url, and its runbook page. */
export const RULE_FILES = [
  { template: 'deploy/helm/elitea/templates/main/security-signals-monitoring.yaml', slug: RUNBOOK_SLUG },
  { template: 'deploy/helm/elitea/templates/llmGateway/prometheusrule.yaml', slug: RUNBOOK_SLUG },
  { template: 'deploy/helm/elitea/templates/monitoring/availability-alerts.yaml', slug: OPERATIONS_SLUG },
  { template: 'deploy/helm/elitea/templates/sandbox/supervisor-alerts.yaml', slug: RUNBOOK_SLUG },
];
const read = (rel) => readFileSync(new URL(rel, REPO), 'utf8');
const page = (slug) => readFileSync(new URL(`../src/content/docs/${slug}.mdx`, import.meta.url), 'utf8');
const TEMPLATE = read(RULE_FILES[0].template);
const GATEWAY_TEMPLATE = read(RULE_FILES[1].template);
const AVAILABILITY_TEMPLATE = read(RULE_FILES[2].template);
const SUPERVISOR_TEMPLATE = read(RULE_FILES[3].template);
const RUNBOOK = page(RUNBOOK_SLUG);
const OPERATIONS_RUNBOOK = page(OPERATIONS_SLUG);

/** Every template under deploy/helm/elitea/templates/ that declares a runbook_url, repo-relative. */
export function templatesWithRunbooks() {
  const root = new URL('deploy/helm/elitea/templates/', REPO);
  return readdirSync(root, { recursive: true })
    .filter((f) => /\.(ya?ml|tpl)$/.test(f))
    .filter((f) => /runbook_url:/.test(readFileSync(new URL(f, root), 'utf8')))
    .map((f) => `deploy/helm/elitea/templates/${f.split('\\').join('/')}`)
    .sort();
}

/** The rules of the template: each `- alert:` with its annotations, up to the next rule. */
export function alertsOf(template) {
  const starts = [...template.matchAll(/^(\s*)- alert:\s*(\S+)\s*$/gm)];
  return starts.map((m, n) => {
    const end = n + 1 < starts.length ? starts[n + 1].index : template.length;
    const body = template.slice(m.index, end);
    const url = /^\s*runbook_url:\s*"([^"]*)"\s*$/m.exec(body)?.[1];
    return { name: m[2], url };
  });
}

/** The slug Starlight gives a heading (github-slugger for plain text). */
export function slug(heading) {
  return heading
    .trim()
    .toLowerCase()
    .replace(/`/g, '')
    .replace(/[^\p{L}\p{N}\s_-]/gu, '')
    .replace(/\s/g, '-');
}

/** The anchors of the page's headings, code blocks left out. */
export function anchorsOf(mdx) {
  const prose = mdx.replace(/```[\s\S]*?```/g, '');
  return new Set([...prose.matchAll(/^#{2,6}\s+(.+?)\s*$/gm)].map((m) => slug(m[1])));
}

/**
 * The pages the template's `$runbook` can be: every assignment of it
 * (`$runbook = ...`, the defaults for an empty main.securitySignalAlerts.runbookUrl).
 */
export function runbookDefaults(template) {
  return [...template.matchAll(/\$runbook\s*=\s*(.+?)\s*\}\}/g)].map((m) => m[1]);
}

/** The problems of one template against one page: none when every alert links its section. */
export function problems(template, mdx, pageSlug = RUNBOOK_SLUG) {
  const anchors = anchorsOf(mdx);
  const out = [];
  for (const assignment of runbookDefaults(template)) {
    if (!assignment.includes(`${pageSlug}/`)) out.push(`$runbook default ${assignment} does not point to ${pageSlug}`);
  }
  for (const alert of alertsOf(template)) {
    const { name } = alert;
    if (!alert.url) {
      out.push(`${name}: no runbook_url annotation`);
      continue;
    }
    // The page is the template's $runbook, held above.
    const url = alert.url.replace(/^\{\{\s*\$runbook\s*\}\}/, `https://docs.example.invalid/${pageSlug}/`);
    const hash = url.indexOf('#');
    const anchor = hash < 0 ? '' : url.slice(hash + 1);
    const target = url.slice(0, hash < 0 ? undefined : hash);
    if (!target.endsWith(`${pageSlug}/`)) out.push(`${name}: runbook_url ${url} does not point to ${pageSlug}`);
    if (!anchor) out.push(`${name}: runbook_url ${url} names no anchor`);
    else if (!anchors.has(anchor)) out.push(`${name}: the runbook has no heading with the anchor #${anchor}`);
  }
  return out;
}

describe('security signal alerts and their runbook', () => {
  it('reads the seven alerts of the Main template and its runbook defaults', () => {
    assert.ok(runbookDefaults(TEMPLATE).length >= 2, 'no $runbook default in the template');
    assert.deepEqual(alertsOf(TEMPLATE).map((a) => a.name).sort(), [
      'EliteaAuthFailureBurst',
      'EliteaEgressRefusalSpike',
      'EliteaSecurityChainBroken',
      'EliteaSecuritySignalHighSeverity',
      'EliteaSecuritySignalIngestLag',
      'EliteaSecuritySignalsDropped',
      'EliteaSecuritySignalsReconciled',
    ]);
  });

  it('reads the five alerts of the gateway template and its runbook defaults', () => {
    assert.ok(runbookDefaults(GATEWAY_TEMPLATE).length >= 2, 'no $runbook default in the gateway template');
    assert.deepEqual(alertsOf(GATEWAY_TEMPLATE).map((a) => a.name).sort(), [
      'EliteaGatewaySecuritySignalsDropped',
      'EliteaGuardrailBlockSpike',
      'EliteaGuardrailFailOpen',
      'EliteaGuardrailVerdictsDropped',
      'EliteaSecuritySignalStreamNearlyFull',
    ]);
  });

  it('gives every alert a runbook_url whose anchor is a heading of the runbook page', () => {
    assert.deepEqual(problems(TEMPLATE, RUNBOOK), []);
    assert.deepEqual(problems(GATEWAY_TEMPLATE, RUNBOOK), []);
  });

  it('reads the sandbox supervisor start alert and its runbook defaults', () => {
    assert.ok(runbookDefaults(SUPERVISOR_TEMPLATE).length >= 2, 'no $runbook default in the supervisor template');
    assert.deepEqual(alertsOf(SUPERVISOR_TEMPLATE).map((a) => a.name), ['EliteaSandboxMaterialPreparationFailing']);
    assert.deepEqual(problems(SUPERVISOR_TEMPLATE, RUNBOOK), []);
  });

  it('reads the nine alerts of the availability template and its runbook defaults', () => {
    assert.ok(runbookDefaults(AVAILABILITY_TEMPLATE).length >= 2, 'no $runbook default in the availability template');
    assert.deepEqual(alertsOf(AVAILABILITY_TEMPLATE).map((a) => a.name).sort(), [
      'EliteaApiAvailabilityBurn',
      'EliteaApiDown',
      'EliteaApiLatencyBurn',
      'EliteaCertificateExpiringSoon',
      'EliteaCommandQueuePending',
      'EliteaCommandQueueWait',
      'EliteaGatewayServerErrors',
      'EliteaProviderErrorRate',
      'EliteaRunFailureRate',
    ]);
  });

  it('gives every availability alert a runbook_url whose anchor is a heading of the operations alerts runbook', () => {
    assert.deepEqual(problems(AVAILABILITY_TEMPLATE, OPERATIONS_RUNBOOK, OPERATIONS_SLUG), []);
  });

  it('lists every template that declares a runbook_url, each against its page', () => {
    assert.deepEqual(templatesWithRunbooks(), RULE_FILES.map((r) => r.template).sort());
    for (const { template, slug } of RULE_FILES) {
      assert.deepEqual(problems(read(template), page(slug), slug), [], template);
    }
  });

  it('fails an alert that points at the other runbook page', () => {
    const template = '        - alert: C\n          annotations:\n            runbook_url: "https://docs.example.invalid/deployment/security-signals-runbook/#c"\n';
    assert.deepEqual(problems(template, '## C\n', OPERATIONS_SLUG), [
      'C: runbook_url https://docs.example.invalid/deployment/security-signals-runbook/#c does not point to deployment/operations-alerts-runbook',
    ]);
  });

  it('keeps the crash-window paragraph on the runbook page', () => {
    // E1.10b (#2650): a gateway replica killed without a shutdown loses
    // about one batch interval, uncounted; the pod restart is the trace.
    assert.match(RUNBOOK, /^#{2,6}\s+The crash window\s*$/m);
    assert.match(RUNBOOK, /killed without a shutdown/);
    assert.match(RUNBOOK, /pod restart/);
  });

  it('fails an alert without a runbook_url, and one whose anchor is missing', () => {
    const template = [
      '        - alert: A',
      '          annotations:',
      '            summary: "x"',
      '        - alert: B',
      '          annotations:',
      '            runbook_url: "https://docs.example.invalid/elsewhere/#b"',
      '        - alert: C',
      '          annotations:',
      '            runbook_url: "https://docs.example.invalid/deployment/security-signals-runbook/#c"',
    ].join('\n');
    const page = '## C\n\ntext\n\n```\n## B\n```\n';
    assert.deepEqual(problems(template, page), [
      'A: no runbook_url annotation',
      'B: runbook_url https://docs.example.invalid/elsewhere/#b does not point to deployment/security-signals-runbook',
      'B: the runbook has no heading with the anchor #b',
    ]);
  });

  it('fails a $runbook default that points elsewhere', () => {
    const template = '{{- $runbook = "https://docs.example.invalid/other/" }}\n        - alert: C\n            runbook_url: "{{ $runbook }}#c"\n';
    assert.deepEqual(problems(template, '## C\n'), [
      '$runbook default "https://docs.example.invalid/other/" does not point to deployment/security-signals-runbook',
    ]);
  });

  it('slugs headings the way the built page does', () => {
    assert.equal(slug('EliteaSecuritySignalHighSeverity'), 'eliteasecuritysignalhighseverity');
    assert.equal(slug('Series that are not exported yet'), 'series-that-are-not-exported-yet');
    assert.equal(slug('Find a `signal`'), 'find-a-signal');
  });
});
