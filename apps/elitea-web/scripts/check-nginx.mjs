#!/usr/bin/env node
/**
 * The web image's nginx configuration, run for real (#4857).
 *
 * It renders `nginx/nginx.conf` and `nginx/spa.conf` with paths of a temporary
 * folder (the same rewrite the native stacks use, `renderSpaConf`), checks them
 * with `nginx -t`, starts nginx on a free loopback port over the output of the
 * app build (`dist/app`, after `npm run build:app`), and asks it:
 *
 *   - every script, style, icon, data and WebAssembly file of the build has a
 *     `.gz` that decompresses to it (or is one a `.gz` would not shrink);
 *   - a caller that accepts gzip gets the `.gz` with `Content-Encoding: gzip`
 *     and `Vary: Accept-Encoding`; a caller that does not gets the file itself;
 *   - the files the image ships under `brand/` answer `no-cache` with an ETag,
 *     and `304` to `If-None-Match`, at `/app/brand/` and below a deep link;
 *   - `index.html` and `config.js` stay `no-store`, hashed assets stay
 *     immutable, and `/healthz` answers 200 from memory.
 *
 * nginx must be on PATH (or NGINX_BIN). A missing nginx is a FAILURE, not a
 * skip: a check that passes without running nginx checks nothing.
 *
 * Usage: node scripts/check-nginx.mjs [--dist <dir>]
 */
import { spawn, spawnSync } from 'node:child_process';
import { cpSync, existsSync, mkdirSync, mkdtempSync, readFileSync, readdirSync, rmSync, statSync, writeFileSync } from 'node:fs';
import http from 'node:http';
import { createServer } from 'node:net';
import { tmpdir } from 'node:os';
import { dirname, extname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { gunzipSync, gzipSync } from 'node:zlib';
import process from 'node:process';

import { renderSpaConf } from '../../../deploy/native/e2e-standalone.mjs';

import { PRECOMPRESSED_EXTENSIONS } from './vite-precompress.mjs';

const APP_DIR = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const NGINX_DIR = join(APP_DIR, 'nginx');

const failures = [];
const check = (condition, message) => {
  if (condition) console.log(`ok: ${message}`);
  else {
    failures.push(message);
    console.error(`FAIL: ${message}`);
  }
};
const die = (message) => {
  console.error(`check-nginx: ${message}`);
  process.exit(2);
};

function parseArgs(argv) {
  const args = { dist: join(APP_DIR, 'dist', 'app') };
  for (let i = 0; i < argv.length; i += 2) {
    if (argv[i] !== '--dist' || !argv[i + 1]) die(`unknown argument ${argv[i]}`);
    args.dist = resolve(argv[i + 1]);
  }
  return args;
}

function files(root) {
  return readdirSync(root).flatMap((entry) => {
    const path = join(root, entry);
    return statSync(path).isDirectory() ? files(path) : [path];
  });
}

async function freePort() {
  return new Promise((resolvePort, reject) => {
    const probe = createServer();
    probe.once('error', reject);
    probe.listen(0, '127.0.0.1', () => {
      const { port } = probe.address();
      probe.close(() => resolvePort(port));
    });
  });
}

/** One request with no automatic decoding: the headers and bytes nginx sent. */
function get(port, path, headers = {}) {
  return new Promise((resolveResponse, reject) => {
    const request = http.get({ host: '127.0.0.1', port, path, headers }, (response) => {
      const chunks = [];
      response.on('data', (chunk) => chunks.push(chunk));
      response.on('end', () => resolveResponse({ status: response.statusCode, headers: response.headers, body: Buffer.concat(chunks) }));
    });
    request.on('error', reject);
  });
}

const { dist } = parseArgs(process.argv.slice(2));
if (!existsSync(join(dist, 'index.html'))) die(`${dist} has no index.html: run \`npm run build:app\` first`);

const nginx = process.env.NGINX_BIN ?? 'nginx';
const version = spawnSync(nginx, ['-V'], { encoding: 'utf8' });
if (version.error || version.status !== 0) die(`nginx is not on PATH (set NGINX_BIN): ${version.error?.message ?? version.stderr}`);
const buildInfo = `${version.stdout}${version.stderr}`;
if (!buildInfo.includes('http_gzip_static_module')) die('this nginx is built without ngx_http_gzip_static_module, which the image needs');
const confPath = /--conf-path=(\S+)/.exec(buildInfo)?.[1];
const mimeTypes = confPath ? join(dirname(confPath), 'mime.types') : '/etc/nginx/mime.types';
if (!existsSync(mimeTypes)) die(`no mime.types at ${mimeTypes}`);

// ── 1. The build wrote a .gz for every listed file ────────────────────────────
const listed = files(dist).filter((path) => PRECOMPRESSED_EXTENSIONS.includes(extname(path).toLowerCase()));
check(listed.length > 100, `the build has files to compress (${listed.length})`);
let withGz = 0;
let withoutGz = 0;
for (const path of listed) {
  const original = readFileSync(path);
  if (existsSync(`${path}.gz`)) {
    withGz++;
    if (!gunzipSync(readFileSync(`${path}.gz`)).equals(original)) check(false, `${path}.gz decompresses to its file`);
  } else {
    withoutGz++;
    if (gzipSync(original, { level: 9 }).length < original.length) check(false, `${path} has a .gz (gzip would shrink it)`);
  }
}
check(withGz > 0 && failures.length === 0, `every listed file has a .gz that decompresses to it, or one gzip cannot shrink (${withGz} with, ${withoutGz} without)`);
for (const extension of ['.js', '.css', '.svg', '.json']) {
  check(listed.some((path) => extname(path) === extension && existsSync(`${path}.gz`)), `a ${extension} file of the build has a .gz`);
}

// ── 2. The configuration, rendered and checked ────────────────────────────────
const work = mkdtempSync(join(tmpdir(), 'elitea-web-nginx-'));
let server;
try {
  const html = join(work, 'html');
  const spa = join(html, 'spa');
  const snippets = join(work, 'snippets');
  mkdirSync(join(work, 'conf.d'), { recursive: true });
  mkdirSync(snippets, { recursive: true });
  mkdirSync(join(work, 'logs'), { recursive: true });
  cpSync(dist, spa, { recursive: true });
  mkdirSync(join(html, 'docs'), { recursive: true });
  writeFileSync(join(html, 'docs', 'index.html'), '<!doctype html><title>docs</title>');
  writeFileSync(join(html, 'config.js'), 'window.elitea_ui_config = {};\n');
  for (const name of readdirSync(NGINX_DIR)) {
    if (name.endsWith('.conf') && name !== 'nginx.conf' && name !== 'spa.conf') cpSync(join(NGINX_DIR, name), join(snippets, name));
  }

  const port = await freePort();
  const main = readFileSync(join(NGINX_DIR, 'nginx.conf'), 'utf8')
    .replaceAll('/tmp/nginx.pid', join(work, 'nginx.pid'))
    .replaceAll('/var/log/nginx/', `${join(work, 'logs')}/`)
    .replaceAll('/etc/nginx/mime.types', mimeTypes)
    .replaceAll('/etc/nginx/conf.d/', `${join(work, 'conf.d')}/`)
    .replace(/\/tmp\/(client|proxy|fastcgi|uwsgi|scgi)_temp/g, `${work}/$1_temp`);
  const spaConf = renderSpaConf(readFileSync(join(NGINX_DIR, 'spa.conf'), 'utf8'), {
    spaDir: spa,
    htmlDir: html,
    snippetsDir: snippets,
    listen: `127.0.0.1:${port}`,
  }).replaceAll('/etc/nginx/mime.types', mimeTypes);
  const mainPath = join(work, 'nginx.conf');
  writeFileSync(mainPath, main);
  writeFileSync(join(work, 'conf.d', 'default.conf'), spaConf);
  check(/^worker_processes 2;$/m.test(main), 'nginx.conf starts two workers');
  check(/^\s*worker_connections 4096;$/m.test(main) && /^worker_rlimit_nofile 8192;$/m.test(main), 'nginx.conf sets 4096 connections and 8192 open files');

  const test = spawnSync(nginx, ['-t', '-p', work, '-c', mainPath, '-e', join(work, 'logs', 'error.log')], { encoding: 'utf8' });
  check(test.status === 0, `nginx -t accepts the configuration${test.status === 0 ? '' : `: ${test.stderr}`}`);
  if (test.status !== 0) throw new Error('configuration refused');

  server = spawn(nginx, ['-p', work, '-c', mainPath, '-e', join(work, 'logs', 'error.log'), '-g', 'daemon off;'], { stdio: 'ignore' });
  for (let attempt = 0; ; attempt++) {
    try {
      await get(port, '/healthz');
      break;
    } catch (error) {
      if (attempt > 50) throw error;
      await new Promise((r) => setTimeout(r, 100));
    }
  }

  // ── 3. Compression ──────────────────────────────────────────────────────────
  const script = listed.find((path) => path.includes('/assets/') && extname(path) === '.js' && existsSync(`${path}.gz`) && statSync(path).size > 4096);
  const url = `/app/assets/${script.slice(script.lastIndexOf('/assets/') + '/assets/'.length)}`;
  const original = readFileSync(script);
  const zipped = await get(port, url, { 'Accept-Encoding': 'gzip' });
  check(zipped.status === 200 && zipped.headers['content-encoding'] === 'gzip', `${url} is served as gzip to a caller that accepts it`);
  check(/Accept-Encoding/i.test(zipped.headers.vary ?? ''), 'the compressed answer carries Vary: Accept-Encoding');
  check(zipped.body.equals(readFileSync(`${script}.gz`)), 'it is the .gz of the build, byte for byte (nginx did not compress it again)');
  check(gunzipSync(zipped.body).equals(original), 'it decompresses to the file');
  check((zipped.headers['cache-control'] ?? '').includes('immutable'), 'a hashed asset stays immutable');
  const plain = await get(port, url);
  check(plain.status === 200 && plain.headers['content-encoding'] === undefined && plain.body.equals(original), 'a caller that does not accept gzip gets the file itself');
  check(/Accept-Encoding/i.test(plain.headers.vary ?? ''), 'and the plain answer carries Vary too');
  const proxied = await get(port, url, { 'Accept-Encoding': 'gzip', Via: '1.1 edge', 'X-Forwarded-For': '203.0.113.9' });
  check(proxied.headers['content-encoding'] === 'gzip', 'a caller that arrives through a proxy gets gzip too (gzip_proxied any)');
  const svg = listed.find((path) => path.includes('/brand/') && extname(path) === '.svg' && existsSync(`${path}.gz`));
  if (svg) {
    const answer = await get(port, `/app/brand/${svg.slice(svg.lastIndexOf('/brand/') + '/brand/'.length)}`, { 'Accept-Encoding': 'gzip' });
    check(answer.headers['content-encoding'] === 'gzip', 'an SVG of the brand folder is served as gzip');
  }

  // ── 4. Brand files revalidate; the shell and the config stay fresh ──────────
  const brandName = existsSync(join(dist, 'brand', 'favicon.svg')) ? 'favicon.svg' : readdirSync(join(dist, 'brand')).find((n) => n.endsWith('.svg'));
  for (const path of [`/app/brand/${brandName}`, `/app/agents/my-agent/brand/${brandName}`]) {
    const first = await get(port, path);
    check(first.status === 200, `${path} answers 200`);
    check(first.headers['cache-control'] === 'no-cache', `${path} is no-cache, not no-store (${first.headers['cache-control']})`);
    check(Boolean(first.headers.etag), `${path} carries an ETag`);
    const again = await get(port, path, { 'If-None-Match': first.headers.etag ?? '' });
    check(again.status === 304 && again.body.length === 0, `${path} answers 304 with no body to If-None-Match`);
  }
  const missing = await get(port, '/app/brand/no-such-file.svg');
  check(missing.status === 404, 'a brand file the image does not ship is a 404, not the shell');
  for (const path of ['/app/config.js', '/app/agents/x/config.js', '/app/index.html', '/app/', '/app/some/deep/link']) {
    const answer = await get(port, path);
    check(answer.headers['cache-control'] === 'no-store', `${path} stays no-store (${answer.headers['cache-control']})`);
  }

  // ── 5. The health path ──────────────────────────────────────────────────────
  const health = await get(port, '/healthz');
  check(health.status === 200 && health.body.toString() === 'ok\n', '/healthz answers 200 "ok"');
  const headHealth = await new Promise((resolveHead, reject) => {
    http.request({ host: '127.0.0.1', port, path: '/healthz', method: 'HEAD' }, (response) => resolveHead(response.statusCode)).on('error', reject).end();
  });
  check(headHealth === 200, '/healthz answers a HEAD request too');
  const access = existsSync(join(work, 'logs', 'access.log')) ? readFileSync(join(work, 'logs', 'access.log'), 'utf8') : '';
  check(!access.includes('/healthz') && !access.includes('/app/assets/') && !access.includes('/app/brand/'), 'the static locations and /healthz stay out of the access log');
  check(access.includes('/app/index.html'), 'the shell is still logged');
} finally {
  server?.kill('SIGTERM');
  await new Promise((r) => setTimeout(r, 200));
  rmSync(work, { recursive: true, force: true });
}

if (failures.length > 0) {
  console.error(`check-nginx: ${failures.length} check(s) failed`);
  process.exit(1);
}
console.log('check-nginx: all checks passed');
