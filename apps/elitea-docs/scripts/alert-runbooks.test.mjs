/**
 * Every security signal alert names its section of the runbook (ADR-0058
 * decision 9, story E0.11b, issue 2637): each alert of the chart template
 * deploy/helm/elitea/templates/main/security-signals-monitoring.yaml carries
 * a runbook_url annotation that points into
 * deployment/security-signals-runbook, and the anchor it names is a heading
 * of that page. An alert added without a runbook section, or a heading
 * renamed under an alert, fails here, before an operator follows a dead link.
 *
 * The anchor is the heading's slug as Starlight builds it (github-slugger:
 * lower case, spaces to hyphens, punctuation dropped). check-dist.mjs checks
 * the built anchors of the links between pages; this test checks the link
 * that lives in the chart, which the docs build never sees.
 */
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { describe, it } from 'node:test';

const REPO = new URL('../../../', import.meta.url);
const TEMPLATE = readFileSync(new URL('deploy/helm/elitea/templates/main/security-signals-monitoring.yaml', REPO), 'utf8');
const RUNBOOK_SLUG = 'deployment/security-signals-runbook';
const RUNBOOK = readFileSync(new URL(`../src/content/docs/${RUNBOOK_SLUG}.mdx`, import.meta.url), 'utf8');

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
export function problems(template, mdx) {
  const anchors = anchorsOf(mdx);
  const out = [];
  for (const assignment of runbookDefaults(template)) {
    if (!assignment.includes(`${RUNBOOK_SLUG}/`)) out.push(`$runbook default ${assignment} does not point to ${RUNBOOK_SLUG}`);
  }
  for (const alert of alertsOf(template)) {
    const { name } = alert;
    if (!alert.url) {
      out.push(`${name}: no runbook_url annotation`);
      continue;
    }
    // The page is the template's $runbook, held above.
    const url = alert.url.replace(/^\{\{\s*\$runbook\s*\}\}/, `https://docs.example.invalid/${RUNBOOK_SLUG}/`);
    const hash = url.indexOf('#');
    const anchor = hash < 0 ? '' : url.slice(hash + 1);
    const page = url.slice(0, hash < 0 ? undefined : hash);
    if (!page.endsWith(`${RUNBOOK_SLUG}/`)) out.push(`${name}: runbook_url ${url} does not point to ${RUNBOOK_SLUG}`);
    if (!anchor) out.push(`${name}: runbook_url ${url} names no anchor`);
    else if (!anchors.has(anchor)) out.push(`${name}: the runbook has no heading with the anchor #${anchor}`);
  }
  return out;
}

describe('security signal alerts and their runbook', () => {
  it('reads the four alerts of the template and its runbook defaults', () => {
    assert.ok(runbookDefaults(TEMPLATE).length >= 2, 'no $runbook default in the template');
    assert.deepEqual(alertsOf(TEMPLATE).map((a) => a.name).sort(), [
      'EliteaSecuritySignalHighSeverity',
      'EliteaSecuritySignalIngestLag',
      'EliteaSecuritySignalsDropped',
      'EliteaSecuritySignalsReconciled',
    ]);
  });

  it('gives every alert a runbook_url whose anchor is a heading of the runbook page', () => {
    assert.deepEqual(problems(TEMPLATE, RUNBOOK), []);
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
