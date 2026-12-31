import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync, existsSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { gunzipSync } from 'node:zlib';
import { expect, it } from 'vitest';

import { PRECOMPRESSED_EXTENSIONS, precompressDirectory } from './vite-precompress.mjs';

const body = (extension) => `/* ${extension} */\n${'a rule that repeats, '.repeat(200)}\n`;

function fixture() {
  const root = mkdtempSync(join(tmpdir(), 'precompress-'));
  mkdirSync(join(root, 'assets'));
  mkdirSync(join(root, 'brand'));
  const files = {
    'assets/index-abc.js': body('js'),
    'assets/index-abc.css': body('css'),
    'brand/logo-mark.svg': `<svg xmlns="http://www.w3.org/2000/svg">${'<path d="M0 0h1v1z"/>'.repeat(100)}</svg>`,
    'blueprints.json': JSON.stringify({ rows: Array.from({ length: 300 }, (_, i) => ({ i, name: 'row' })) }),
    'assets/engine.wasm': body('wasm'),
    'site.webmanifest': JSON.stringify({ name: 'x', icons: Array.from({ length: 40 }, () => ({ src: 'a.png', sizes: '192x192' })) }),
    'index.html': `<!doctype html>${'<p>page</p>'.repeat(100)}`,
    'assets/photo.png': 'not compressed by this step',
  };
  for (const [name, content] of Object.entries(files)) writeFileSync(join(root, name), content);
  return { root, files };
}

it('every listed type gets a .gz that decompresses to the original', () => {
  const { root, files } = fixture();
  try {
    const written = precompressDirectory(root);
    for (const extension of PRECOMPRESSED_EXTENSIONS) {
      const names = Object.keys(files).filter((name) => name.endsWith(extension));
      expect(names.length, `the fixture has a ${extension} file`).toBeGreaterThan(0);
      for (const name of names) {
        expect(written, `${name} has a .gz`).toContain(join(root, `${name}.gz`));
        expect(gunzipSync(readFileSync(join(root, `${name}.gz`))).toString()).toBe(files[name]);
      }
    }
  } finally {
    rmSync(root, { recursive: true });
  }
});

it('other files and the originals are left alone', () => {
  const { root, files } = fixture();
  try {
    precompressDirectory(root);
    expect(existsSync(join(root, 'index.html.gz'))).toBe(false);
    expect(existsSync(join(root, 'assets/photo.png.gz'))).toBe(false);
    for (const [name, content] of Object.entries(files)) expect(readFileSync(join(root, name), 'utf8'), `${name} unchanged`).toBe(content);
  } finally {
    rmSync(root, { recursive: true });
  }
});

it('a file that does not shrink gets no .gz, and a second run adds nothing', () => {
  const { root } = fixture();
  try {
    writeFileSync(join(root, 'tiny.js'), 'x');
    const first = precompressDirectory(root);
    expect(existsSync(join(root, 'tiny.js.gz'))).toBe(false);
    const second = precompressDirectory(root);
    expect(second.sort()).toEqual(first.sort());
    expect(second.some((name) => name.endsWith('.gz.gz'))).toBe(false);
  } finally {
    rmSync(root, { recursive: true });
  }
});
