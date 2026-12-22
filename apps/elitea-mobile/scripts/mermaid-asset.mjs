#!/usr/bin/env node
/**
 * The wiki reader's diagram script (#3994 L9), as an app asset: copies
 * node_modules/mermaid/dist/mermaid.min.js (the self-contained build, pinned in
 * package.json on its own, not the web app's version) to assets/generated/mermaid.min.txt,
 * which Metro bundles as a file (`txt` in `assetExts`, metro.config.js). The
 * diagram WebView reads it from the app and loads nothing from the network.
 *
 * Runs from `postinstall`, so `npm ci` (CI, EAS) writes it before a bundle,
 * typecheck or test. The output is not committed (assets/generated/ is ignored).
 *
 *   node scripts/mermaid-asset.mjs           write the asset
 *   node scripts/mermaid-asset.mjs --check   exit 1 when it is missing or stale
 */
import { copyFileSync, existsSync, mkdirSync, readFileSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import process from 'node:process';
import { fileURLToPath } from 'node:url';

const ROOT = resolve(dirname(fileURLToPath(import.meta.url)), '..');
export const SOURCE = join(ROOT, 'node_modules', 'mermaid', 'dist', 'mermaid.min.js');
export const TARGET = join(ROOT, 'assets', 'generated', 'mermaid.min.txt');

export function isCurrent(source = SOURCE, target = TARGET) {
  return existsSync(target) && readFileSync(source).equals(readFileSync(target));
}

function main() {
  if (!existsSync(SOURCE)) {
    console.error(`mermaid-asset: ${SOURCE} is missing; run npm ci in apps/elitea-mobile`);
    process.exit(1);
  }
  if (process.argv.includes('--check')) {
    if (!isCurrent()) {
      console.error('mermaid-asset: assets/generated/mermaid.min.txt is missing or stale; run node scripts/mermaid-asset.mjs');
      process.exit(1);
    }
    return;
  }
  mkdirSync(dirname(TARGET), { recursive: true });
  copyFileSync(SOURCE, TARGET);
}

if (process.argv[1] === fileURLToPath(import.meta.url)) main();
