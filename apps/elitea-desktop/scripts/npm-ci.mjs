/**
 * `npm ci` for the jobs that fetch cold (macOS, Windows, packaging), tried
 * again when the network broke.
 *
 *   node npm-ci.mjs <dir> [<dir> …]
 *
 * npm's own `fetch-retries` covers a request that fails to start. A connection
 * that breaks in the middle of a download ends the whole install
 * (`npm error code ECONNRESET`, `network aborted`), which failed a packaging
 * job. `npm ci` starts from an empty node_modules, so a second try is safe, and
 * what was fetched is in npm's cache. Any other failure (a lock file that does
 * not match, a failing script) is reported at once.
 */
import { spawnSync } from 'node:child_process';
import { setTimeout as sleep } from 'node:timers/promises';
import { pathToFileURL } from 'node:url';

const ATTEMPTS = 3;
const PAUSE_MS = 10_000;
const NETWORK = /npm error (?:code|errno) (?:ECONNRESET|ECONNREFUSED|ETIMEDOUT|EAI_AGAIN|ENOTFOUND|EPIPE|ERR_SOCKET_TIMEOUT|E50[0234])\b/;

/** Whether npm's output names a network failure. */
export function isNetworkFailure(output) {
  return NETWORK.test(output);
}

function npmCi(dir) {
  // npm is a .cmd file on Windows, which only a shell starts; the arguments
  // are constants and the directory is the working directory, not an argument.
  const result = spawnSync('npm ci', { cwd: dir, shell: true, encoding: 'utf8', stdio: ['ignore', 'inherit', 'pipe'], maxBuffer: 64 * 1024 * 1024 });
  process.stderr.write(result.stderr ?? '');
  if (result.error) throw result.error;
  return { status: result.status ?? 1, output: result.stderr ?? '' };
}

/** Install `dir`; the exit status of the last try. */
export async function install(dir, { run = npmCi, pause = sleep, log = console.log } = {}) {
  for (let attempt = 1; ; attempt += 1) {
    const { status, output } = run(dir);
    if (status === 0 || attempt === ATTEMPTS || !isNetworkFailure(output)) return status;
    log(`::warning::npm ci in ${dir}: the network failed (attempt ${attempt} of ${ATTEMPTS}); trying again`);
    await pause(attempt * PAUSE_MS);
  }
}

if (process.argv[1] !== undefined && import.meta.url === pathToFileURL(process.argv[1]).href) {
  const dirs = process.argv.slice(2);
  if (dirs.length === 0) {
    console.error('usage: node npm-ci.mjs <dir> [<dir> …]');
    process.exit(2);
  }
  for (const dir of dirs) {
    const status = await install(dir);
    if (status !== 0) process.exit(status);
  }
}
