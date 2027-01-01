#!/usr/bin/env node
/**
 * Checks the BUILT site (run after `npm run build`):
 *
 *  - every internal link resolves to a built page, and its #anchor to an id
 *    on that page; no link escapes the base (a root-relative link without
 *    it would 404 under /docs/ and on GitHub Pages);
 *  - every internal image source resolves to a built file under the base;
 *  - no page has two elements with one id (an accordion titled like a
 *    heading would steal its anchor);
 *  - every docs link the web app hard-codes (`docsLink('…')`, `*_DOCS_PATH = '…'`
 *    and '/docs/…' literals in apps/elitea-web/src) names a page and anchor that exist;
 *  - every inline <script> is listed by hash in apps/elitea-web/nginx/docs-security-headers.conf,
 *    the CSP the web image serves /docs/ with (no 'unsafe-inline').
 *    `--write-csp` rewrites that list from the build instead.
 *
 * DOCS_BASE must match the build's (default /docs/).
 */
import { createHash } from 'node:crypto';
import { existsSync, readdirSync, readFileSync, writeFileSync } from 'node:fs';
import { join, relative } from 'node:path';
import { fileURLToPath } from 'node:url';

const ROOT = fileURLToPath(new URL('..', import.meta.url));
const DIST = join(ROOT, 'dist');
const CSP_FILE = join(ROOT, '../elitea-web/nginx/docs-security-headers.conf');
const base = process.env.DOCS_BASE ?? '/docs/';
const writeCsp = process.argv.includes('--write-csp');

function walk(dir) {
  return readdirSync(dir, { withFileTypes: true }).flatMap((entry) => {
    const full = join(dir, entry.name);
    if (entry.isDirectory()) return entry.name === 'pagefind' || entry.name === '_astro' ? [] : walk(full);
    return entry.name.endsWith('.html') ? [full] : [];
  });
}

const pages = new Map();
const WEB_SRC = join(ROOT, '../elitea-web/src');
for (const file of walk(DIST)) {
  const html = readFileSync(file, 'utf8');
  pages.set(relative(DIST, file).replace(/\\/g, '/'), {
    idList: [...html.matchAll(/\sid="([^"]+)"/g)].map((m) => m[1]),
    hrefs: [...html.matchAll(/<a\s[^>]*href="([^"]*)"/g)].map((m) => m[1].replaceAll('&amp;', '&')),
    images: [...html.matchAll(/<img\s[^>]*src="([^"]*)"/g)].map((m) => m[1].replaceAll('&amp;', '&')),
    scripts: [...html.matchAll(/<script(?![^>]*\bsrc=)[^>]*>([\s\S]*?)<\/script>/g)].map((m) => m[1]),
  });
}

for (const page of pages.values()) page.ids = new Set(page.idList);

function pageFor(path) {
  const clean = decodeURIComponent(path).replace(/^\/+/, '');
  for (const candidate of [clean, `${clean.replace(/\/$/, '')}/index.html`, `${clean}.html`]) {
    if (pages.has(candidate)) return candidate;
  }
  return existsSync(join(DIST, clean)) ? clean : undefined;
}

const problems = [];
// The split: the public build (DOCS_SITE set) has the landing at the root;
// the instance build has the documentation home and no landing copy.
const rootHtml = readFileSync(join(DIST, 'index.html'), 'utf8');
const LANDING_HEADLINE = 'The AI platform your company owns and controls';
if (process.env.DOCS_SITE) {
  if (!rootHtml.includes(LANDING_HEADLINE)) problems.push('public build: landing headline missing at the root');
} else {
  if (rootHtml.includes(LANDING_HEADLINE)) problems.push('instance build: landing headline at the root; /docs/ must open as documentation');
  if (rootHtml.includes('landing-workspace')) problems.push('instance build: landing screenshot referenced at the root');
  if (!/<html[^>]*data-has-sidebar/.test(rootHtml) || !rootHtml.includes('starlight-sidebar-topics')) problems.push('instance build: the documentation home has no side menu');
  if (!rootHtml.includes('Where to start')) problems.push('instance build: documentation home missing at the root');
}
for (const [page, { idList, ids }] of pages) {
  if (idList.length === ids.size) continue;
  const seen = new Set();
  for (const id of idList) {
    if (seen.has(id)) problems.push(`${page}: two elements have id="${id}"`);
    seen.add(id);
  }
}

function checkAnchor(from, href, target, anchor) {
  if (anchor && anchor !== '_top' && pages.has(target) && !pages.get(target).ids.has(decodeURIComponent(anchor))) {
    problems.push(`${from}: ${href} names no heading on ${target}`);
  }
}

// The web app's links into the docs, which a docs rename would otherwise
// break unseen (they live in another app, so no page links them).
function walkSource(dir) {
  return readdirSync(dir, { withFileTypes: true }).flatMap((entry) => {
    const full = join(dir, entry.name);
    if (entry.isDirectory()) return walkSource(full);
    return /\.tsx?$/.test(entry.name) && !/\.(test|stories)\.tsx?$/.test(entry.name) ? [full] : [];
  });
}
if (existsSync(WEB_SRC)) {
  for (const file of walkSource(WEB_SRC)) {
    const source = readFileSync(file, 'utf8');
    const from = relative(ROOT, file);
    const links = [
      ...[...source.matchAll(/docsLink\(\s*['`]([^'`$]+)['`]/g)].map((m) => m[1]),
      ...[...source.matchAll(/['`]\/docs\/([^'`$\s]*)['`]/g)].map((m) => m[1]),
      ...[...source.matchAll(/_DOCS_PATH\s*=\s*['`]([^'`$]+)['`]/g)].map((m) => m[1]),
    ];
    for (const link of links) {
      const [path, anchor] = link.split('#');
      const target = path === '' ? 'index.html' : pageFor(path);
      if (target === undefined) problems.push(`${from}: docs link /docs/${link} matches no page`);
      else checkAnchor(from, `/docs/${link}`, target, anchor);
    }
  }
}

for (const [page, { hrefs }] of pages) {
  for (const href of hrefs) {
    if (/^([a-z]+:|\/\/)/i.test(href)) continue;
    const [path, anchor] = href.split('#');
    let target = page;
    if (path !== '') {
      if (!path.startsWith('/')) continue; // relative links are Starlight's own (none in content)
      if (!path.startsWith(base)) {
        problems.push(`${page}: ${href} is outside the base ${base}`);
        continue;
      }
      target = pageFor(path.slice(base.length));
      if (target === undefined) {
        problems.push(`${page}: ${href} matches no page`);
        continue;
      }
    }
    checkAnchor(page, href, target, anchor);
  }
}

for (const [page, { images }] of pages) {
  for (const src of images) {
    if (/^([a-z]+:|\/\/)/i.test(src)) continue;
    if (!src.startsWith('/')) continue;
    if (!src.startsWith(base)) {
      problems.push(`${page}: image ${src} is outside the base ${base}`);
      continue;
    }
    if (!existsSync(join(DIST, decodeURIComponent(src.slice(base.length))))) {
      problems.push(`${page}: image ${src} matches no built file`);
    }
  }
}

const hashes = [...new Set([...pages.values()].flatMap((p) => p.scripts).map((s) => `'sha256-${createHash('sha256').update(s).digest('base64')}'`))].sort();
const csp = readFileSync(CSP_FILE, 'utf8');
const marker = /(script-src 'self' 'wasm-unsafe-eval')[^;]*;/;
if (writeCsp) {
  writeFileSync(CSP_FILE, csp.replace(marker, `$1 ${hashes.join(' ')};`));
  console.log(`wrote ${hashes.length} inline script hashes to ${relative(ROOT, CSP_FILE)}`);
} else {
  const listed = new Set(marker.exec(csp)?.[0].match(/'sha256-[^']+'/g) ?? []);
  for (const hash of hashes) if (!listed.has(hash)) problems.push(`inline script ${hash} is not in ${relative(ROOT, CSP_FILE)} (run with --write-csp after checking it)`);
  for (const hash of listed) if (!hashes.includes(hash)) problems.push(`${relative(ROOT, CSP_FILE)} lists ${hash}, which no page has`);
}

if (pages.size < 100) problems.push(`only ${pages.size} pages were built`);
for (const problem of problems) console.error(problem);
console.log(`${pages.size} pages, ${[...pages.values()].reduce((n, p) => n + p.hrefs.length, 0)} links, ${hashes.length} inline scripts: ${problems.length} problem(s)`);
process.exit(problems.length === 0 ? 0 : 1);
