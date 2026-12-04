/**
 * The coverage statement of ADR-0058 decision 3 (story E1.13, issue 2354)
 * must not go stale: every route and request part the gateway's guardrails
 * do not inspect is listed in the gateway's code
 * (services/elitea-llm-gateway/internal/api/inspection_coverage.go, held
 * against the real router by inspection_coverage_test.go), and the page
 * admin/enterprise-controls/content-controls.mdx names each of them with its
 * reason, word for word, in the section "What the gateway does not inspect".
 */
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { describe, it } from 'node:test';

const REPO = new URL('../../../', import.meta.url);
const GO = readFileSync(new URL('services/elitea-llm-gateway/internal/api/inspection_coverage.go', REPO), 'utf8');
const PAGE = readFileSync(
  new URL('../src/content/docs/admin/enterprise-controls/content-controls.mdx', import.meta.url),
  'utf8',
);

/** The body of one `var Name = []T{ ... }` list of the Go file. */
function goList(name) {
  const start = GO.indexOf(`var ${name} = []`);
  assert.ok(start >= 0, `inspection_coverage.go has no list ${name}`);
  const end = GO.indexOf('\n}\n', start);
  assert.ok(end > start, `the list ${name} is not closed`);
  return GO.slice(start, end);
}

const ROUTE = /\{Method: "(\w+)", Pattern: "([^"]+)", Reason: "([^"]+)"\}/g;
const PART = /\{Part: "([^"]+)", Reason: "([^"]+)"\}/g;

const routes = [...goList('UninspectedRoutes').matchAll(ROUTE)].map(([, method, pattern, reason]) => ({
  method,
  pattern,
  reason,
}));
const parts = [...goList('UninspectedParts').matchAll(PART)].map(([, part, reason]) => ({ part, reason }));

/** The section of the page, from its heading to the next `### `. */
function section() {
  const heading = '### What the gateway does not inspect';
  const start = PAGE.indexOf(heading);
  assert.ok(start >= 0, `content-controls.mdx has no section "${heading}"`);
  const next = PAGE.indexOf('\n### ', start + heading.length);
  return PAGE.slice(start, next < 0 ? undefined : next);
}

describe('the gateway inspection coverage statement', () => {
  it('reads the lists from the Go file', () => {
    assert.ok(routes.length >= 10, `only ${routes.length} uninspected routes parsed: keep each entry on one line`);
    assert.ok(parts.length >= 1, 'no uninspected part parsed');
    const entries = (goList('UninspectedRoutes').match(/\{Method:/g) ?? []).length;
    assert.equal(routes.length, entries, 'an uninspected route entry is not in the one-line form the test reads');
  });

  it('lists every uninspected route with its reason', () => {
    const text = section();
    for (const { method, pattern, reason } of routes) {
      const row = `| \`${method} ${pattern}\` | ${reason} |`;
      assert.ok(text.includes(row), `the page does not list ${method} ${pattern} with its reason; add the row:\n${row}`);
    }
  });

  it('lists every uninspected request part with its reason', () => {
    const text = section();
    for (const { part, reason } of parts) {
      const row = `| ${part} | ${reason} |`;
      assert.ok(text.includes(row), `the page does not list the part "${part}" with its reason; add the row:\n${row}`);
    }
  });

  it('states the provider refusal signal', () => {
    const text = section();
    assert.match(text, /content\.provider_refusal/);
    assert.match(text, /#### Provider refusals/);
  });
});
