/**
 * The coverage statement of ADR-0058 decision 3 (story E1.13, issue 2354)
 * must not go stale: every route and request part the gateway's guardrails
 * do not inspect is listed in the gateway's code
 * (services/elitea-llm-gateway/internal/api/inspection_coverage.go, held
 * against the real router by inspection_coverage_test.go, which also holds
 * testdata/inspection_coverage.json equal to the lists), and the page
 * console/enterprise-controls/content-controls.mdx names each of them with its
 * reason, word for word, in the section "What the gateway does not inspect".
 */
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { describe, it } from 'node:test';

const REPO = new URL('../../../', import.meta.url);
const COVERAGE = JSON.parse(
  readFileSync(new URL('services/elitea-llm-gateway/internal/api/testdata/inspection_coverage.json', REPO), 'utf8'),
);
const PAGE = readFileSync(
  new URL('../src/content/docs/console/enterprise-controls/content-controls.mdx', import.meta.url),
  'utf8',
);

/** The section of the page, from its heading to the next `### `. */
function section() {
  const heading = '### What the gateway does not inspect';
  const start = PAGE.indexOf(heading);
  assert.ok(start >= 0, `content-controls.mdx has no section "${heading}"`);
  const next = PAGE.indexOf('\n### ', start + heading.length);
  return PAGE.slice(start, next < 0 ? undefined : next);
}

describe('the gateway inspection coverage statement', () => {
  it('reads the lists the gateway exports', () => {
    assert.ok(Array.isArray(COVERAGE.uninspected_routes) && COVERAGE.uninspected_routes.length > 0, 'no uninspected route');
    assert.ok(Array.isArray(COVERAGE.uninspected_parts) && COVERAGE.uninspected_parts.length > 0, 'no uninspected part');
  });

  it('lists every uninspected route with its reason', () => {
    const text = section();
    for (const { method, pattern, reason } of COVERAGE.uninspected_routes) {
      const row = `| \`${method} ${pattern}\` | ${reason} |`;
      assert.ok(text.includes(row), `the page does not list ${method} ${pattern} with its reason; add the row:\n${row}`);
    }
  });

  it('lists every uninspected request part with its reason', () => {
    const text = section();
    for (const { part, reason } of COVERAGE.uninspected_parts) {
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
