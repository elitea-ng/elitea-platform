import assert from 'node:assert/strict';
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';

import { isCurrent } from './mermaid-asset.mjs';

const ROOT = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const read = (path) => JSON.parse(readFileSync(path, 'utf8'));

test('the diagram script is the Mermaid version the web app draws with', () => {
  const mobile = read(join(ROOT, 'package.json')).dependencies.mermaid;
  const web = read(join(ROOT, '..', 'elitea-web', 'package.json')).dependencies.mermaid;
  assert.equal(mobile, web);
});

test('postinstall writes the diagram asset, and the asset is not committed', () => {
  assert.match(read(join(ROOT, 'package.json')).scripts.postinstall, /node scripts\/mermaid-asset\.mjs/);
  assert.match(readFileSync(join(ROOT, '.gitignore'), 'utf8'), /^assets\/generated\/$/m);
});

test('Metro bundles the asset as a file', () => {
  assert.match(readFileSync(join(ROOT, 'metro.config.js'), 'utf8'), /assetExts.*'txt'/);
});

test('isCurrent: a missing, a stale and a current copy', () => {
  const dir = mkdtempSync(join(tmpdir(), 'mermaid-asset-'));
  try {
    const source = join(dir, 'mermaid.min.js');
    const target = join(dir, 'mermaid.min.txt');
    writeFileSync(source, 'mermaid 12.4.1');
    assert.equal(isCurrent(source, target), false, 'missing');
    writeFileSync(target, 'mermaid 12.4.0');
    assert.equal(isCurrent(source, target), false, 'stale');
    writeFileSync(target, 'mermaid 12.4.1');
    assert.equal(isCurrent(source, target), true, 'current');
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('CI checks the asset after the install and before typecheck and tests', () => {
  const workflow = readFileSync(join(ROOT, '..', '..', '.github', 'workflows', 'ci-mobile.yml'), 'utf8');
  const install = workflow.indexOf('npm ci --no-audit --no-fund');
  const check = workflow.indexOf('npm run check:mermaid-asset');
  assert.ok(install >= 0 && check > install, 'the check runs after npm ci');
  assert.ok(check < workflow.indexOf('npm run typecheck') && check < workflow.indexOf('npm test'), 'and before typecheck and tests');
});
