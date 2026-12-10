/**
 * The monitoring guide names only series that exist, and lists every alert
 * with a working runbook link (ADR-0058 E8.18, issue 2456).
 *
 * - Every backticked metric name on deployment/monitoring.mdx (a name with a
 *   known exporter prefix, optionally with a histogram suffix) is a family of
 *   a recorded scrape fixture under deploy/helm/tests/fixtures/dashboards/
 *   (the fixtures the dashboard query test holds to each service's exported
 *   families, scripts/ci/metric-names.mjs). A series renamed or never built
 *   fails here, before an operator writes a query over it.
 * - Every alert declared in a chart template under deploy/helm/elitea/
 *   templates/ (`- alert: Name`) is a row of the page's alert table, and the
 *   row's link names a page of the docs and a heading of that page. An alert
 *   added to the chart without a row, or a runbook heading renamed, fails.
 */
import assert from 'node:assert/strict';
import { existsSync, readdirSync, readFileSync } from 'node:fs';
import { describe, it } from 'node:test';
import { anchorsOf } from './alert-runbooks.test.mjs';

const REPO = new URL('../../../', import.meta.url);
const DOCS = new URL('../src/content/docs/', import.meta.url);
const FIXTURES = new URL('deploy/helm/tests/fixtures/dashboards/', REPO);
const TEMPLATES = new URL('deploy/helm/elitea/templates/', REPO);
const PAGE = readFileSync(new URL('deployment/monitoring.mdx', DOCS), 'utf8');

/** The prefixes of the platform's and its exporters' metric families. */
const PREFIX = /^(?:elitea|gateway|http_server|rpc_server|db_pool|nats|budget_writeback|proxy_server)_[a-z0-9_]+$/;
const SUFFIX = /_(?:bucket|sum|count)$/;

/** Every family a fixture records (its `# TYPE` lines). */
export function fixtureFamilies() {
  const out = new Set();
  for (const f of readdirSync(FIXTURES).filter((n) => n.endsWith('.prom'))) {
    for (const m of readFileSync(new URL(f, FIXTURES), 'utf8').matchAll(/^# TYPE (\S+) \S+$/gm)) out.add(m[1]);
  }
  return out;
}

/** The backticked metric names of a page, code blocks left out. */
export function metricNamesOf(mdx) {
  const prose = mdx.replace(/```[\s\S]*?```/g, '');
  return [...new Set([...prose.matchAll(/`([a-z][a-z0-9_]*)`/g)].map((m) => m[1]).filter((n) => PREFIX.test(n)))];
}

/** The names of mdx not recorded by any fixture (a histogram's samples count as its family). */
export function unknownMetrics(mdx, families) {
  return metricNamesOf(mdx).filter((n) => !families.has(n) && !families.has(n.replace(SUFFIX, '')));
}

/** Every alert the chart templates declare. */
export function chartAlerts() {
  const out = new Set();
  for (const f of readdirSync(TEMPLATES, { recursive: true }).filter((n) => /\.(ya?ml|tpl)$/.test(n))) {
    for (const m of readFileSync(new URL(f, TEMPLATES), 'utf8').matchAll(/^\s*- alert:\s*(\S+)\s*$/gm)) out.add(m[1]);
  }
  return out;
}

/** The rows of the page's alert table: alert -> the link of its row. */
export function alertRows(mdx) {
  const rows = new Map();
  for (const m of mdx.matchAll(/^\| `(Elitea[A-Za-z]+)` \|.*\]\((\/[^)\s]+)\) \|$/gm)) rows.set(m[1], m[2]);
  return rows;
}

/** The problem of one docs link (`/page#anchor`), or null. */
export function linkProblem(link) {
  const [path, anchor] = link.split('#');
  const page = new URL(`${path.replace(/^\//, '').replace(/\/$/, '')}.mdx`, DOCS);
  if (!existsSync(page)) return `${link}: no page ${path}`;
  if (!anchor) return `${link}: names no heading`;
  if (!anchorsOf(readFileSync(page, 'utf8')).has(anchor)) return `${link}: ${path} has no heading #${anchor}`;
  return null;
}

describe('the monitoring guide', () => {
  it('names only series a scrape fixture records', () => {
    const families = fixtureFamilies();
    assert.ok(families.size > 20, 'the fixtures were read');
    assert.ok(metricNamesOf(PAGE).length >= 5, 'the page names series');
    assert.deepEqual(unknownMetrics(PAGE, families), []);
  });

  it('fails a series no fixture records', () => {
    const families = new Set(['gateway_requests_total', 'elitea_worker_run_duration_seconds']);
    assert.deepEqual(
      unknownMetrics('`gateway_requests_total`, `elitea_worker_run_duration_seconds_bucket`, `gateway_made_up_total`, `monitoring.enabled`', families),
      ['gateway_made_up_total'],
    );
  });

  it('lists every alert of the chart with a link to a heading of its runbook', () => {
    const alerts = chartAlerts();
    assert.ok(alerts.size >= 30, 'the templates were read');
    const rows = alertRows(PAGE);
    assert.deepEqual([...alerts].filter((a) => !rows.has(a)).sort(), [], 'alerts without a row');
    assert.deepEqual([...rows.keys()].filter((a) => !alerts.has(a)).sort(), [], 'rows for no alert');
    assert.deepEqual([...rows.values()].map(linkProblem).filter(Boolean), []);
  });

  it('fails a link to a missing page or heading', () => {
    assert.equal(linkProblem('/deployment/operations-alerts-runbook#eliteaapidown'), null);
    assert.match(linkProblem('/deployment/operations-alerts-runbook#no-such-alert'), /has no heading/);
    assert.match(linkProblem('/deployment/no-such-page#x'), /no page/);
  });

  it('is linked from the configuration and operations pages', () => {
    for (const page of ['deployment/configuration.mdx', 'deployment/operations.mdx']) {
      assert.match(readFileSync(new URL(page, DOCS), 'utf8'), /\]\(\/deployment\/monitoring[)#]/, page);
    }
  });
});
