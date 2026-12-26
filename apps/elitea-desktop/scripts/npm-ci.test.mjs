import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';

import { install, isNetworkFailure } from './npm-ci.mjs';

const RESET = { status: 1, output: 'npm error code ECONNRESET\nnpm error network aborted\n' };
const LOCK = { status: 1, output: 'npm error code EUSAGE\nnpm error `npm ci` can only install packages when your package.json and package-lock.json are in sync\n' };
const OK = { status: 0, output: '' };

async function installing(answers) {
  const calls = [];
  const pauses = [];
  const status = await install('web', { run: (dir) => (calls.push(dir), answers[calls.length - 1]), pause: async (ms) => void pauses.push(ms), log: () => {} });
  return { status, calls: calls.length, pauses };
}

test('a broken connection is tried again', async () => {
  assert.deepEqual(await installing([RESET, OK]), { status: 0, calls: 2, pauses: [10_000] });
});

test('three broken connections fail the install', async () => {
  assert.deepEqual(await installing([RESET, RESET, RESET]), { status: 1, calls: 3, pauses: [10_000, 20_000] });
});

test('any other failure is reported at once', async () => {
  assert.deepEqual(await installing([LOCK]), { status: 1, calls: 1, pauses: [] });
  assert.equal(isNetworkFailure('npm error code E404'), false);
  assert.equal(isNetworkFailure('npm error code E503'), true);
});

test('no directory is a usage error', () => {
  const script = fileURLToPath(new URL('./npm-ci.mjs', import.meta.url));
  assert.equal(spawnSync(process.execPath, [script]).status, 2);
});
