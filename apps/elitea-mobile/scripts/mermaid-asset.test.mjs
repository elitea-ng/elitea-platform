import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';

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
