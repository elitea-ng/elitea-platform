/**
 * The staging runbook shows the values file CI renders (#3880): the chart's
 * deploy/helm/elitea/values-cloud-executor-gke.yaml, rendered by
 * deploy/helm/tests/render-cloud-executor-gke.sh. The page holds a copy so a
 * reader need not open the repository, so the copy must be the file, byte for
 * byte, or the page documents values CI never rendered.
 */
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';

const PAGE = readFileSync(fileURLToPath(new URL('../src/content/docs/deployment/cloud-executor-staging.mdx', import.meta.url)), 'utf8');
const VALUES = readFileSync(fileURLToPath(new URL('../../../deploy/helm/elitea/values-cloud-executor-gke.yaml', import.meta.url)), 'utf8');

describe('cloud executor staging runbook', () => {
  it('shows the values file CI renders, unchanged', () => {
    const blocks = [...PAGE.matchAll(/^```yaml\n([\s\S]*?)^```$/gm)].map((match) => match[1]);
    assert.ok(blocks.includes(VALUES), 'no yaml block of the page equals deploy/helm/elitea/values-cloud-executor-gke.yaml');
  });

  it('lists the package hosts and says what is not verified', () => {
    for (const host of ['github.com', 'api.github.com', 'proxy.golang.org', 'sum.golang.org', 'index.crates.io', 'static.crates.io', 'registry.npmjs.org']) {
      assert.ok(PAGE.includes(`\`${host}\``), `the allowlist table lacks ${host}`);
    }
    assert.match(PAGE, /^## Not verified$/m);
    assert.match(PAGE, /#3863/);
  });
});
