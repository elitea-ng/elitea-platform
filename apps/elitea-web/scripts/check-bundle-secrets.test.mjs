import { spawnSync } from 'node:child_process';
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import { afterEach, describe, expect, it } from 'vitest';

/**
 * The bundle secret gate runs as a child process against a synthetic dist/
 * that holds the three sentinels, so no real build is needed.
 */
const SCRIPT = fileURLToPath(new URL('./check-bundle-secrets.mjs', import.meta.url));
const SENTINELS = 'window.elitea_ui_config = { vite_server_url: __ENV__ };';

let workspace = null;
afterEach(() => {
  if (workspace) rmSync(workspace, { recursive: true, force: true });
  workspace = null;
});

function runOn(bundle) {
  workspace = mkdtempSync(path.join(tmpdir(), 'bundle-secrets-'));
  mkdirSync(path.join(workspace, 'dist'));
  writeFileSync(path.join(workspace, 'dist', 'index.js'), `${SENTINELS}\n${bundle}\n`);
  return spawnSync(process.execPath, [SCRIPT, '--root', workspace], { encoding: 'utf8' });
}

describe('check-bundle-secrets', () => {
  it('passes a bundle with the sentinels and no credential', () => {
    expect(runOn('const x = 1;').status).toBe(0);
  });

  // Issue 2960: a personal access token baked into the bundle fails the gate.
  it('refuses a hard-coded personal access token', () => {
    const result = runOn('const t = "elitea_pat_42_q3Vt0bJx8yK2pZ5cR7nL1wE9sF4hD6gA0mT3vU8iO2k";');
    expect(result.status).toBe(1);
    expect(result.stderr).toContain('personal access token literal');
  });
});
