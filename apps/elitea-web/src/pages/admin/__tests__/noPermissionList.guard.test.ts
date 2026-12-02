// @vitest-environment node
/**
 * The console reads no permission list (ADR-0059 decision 6; R4.9, issue
 * 2623). What an admin page shows comes from the capability document alone:
 * the items' levels and the actions it holds. The served page carries no
 * `permissions` or `roles`, and no source may read them again or bring back
 * the old navigation's modules or the `admin_console_areas` switch.
 *
 * A source test over every web source outside the tests and the generated
 * client (the spec no longer names the switch, so a generated hit would fail
 * the codegen check first).
 */
import { readFileSync, readdirSync } from 'node:fs';
import { join, relative } from 'node:path';
import { fileURLToPath } from 'node:url';

import { describe, expect, it } from 'vitest';

const SRC_DIR = fileURLToPath(new URL('../../..', import.meta.url));
const SKIP: ReadonlySet<string> = new Set(['generated', '__tests__', 'test']);
const SOURCE_RE = /\.(ts|tsx)$/;
const TEST_RE = /\.(test|spec|stories)\.(ts|tsx)$/;

function walk(dir: string): string[] {
  return readdirSync(dir, { withFileTypes: true }).flatMap((entry) => {
    const path = join(dir, entry.name);
    if (entry.isDirectory()) return SKIP.has(entry.name) ? [] : walk(path);
    return SOURCE_RE.test(entry.name) && !TEST_RE.test(entry.name) ? [path] : [];
  });
}

/** What the removal took away, each with why it must not come back. */
const FORBIDDEN: readonly (readonly [RegExp, string])[] = [
  [/admin_ui_config\??\.(permissions|roles)\b/, 'reads the removed permission list'],
  [/\badminUiShowsControlFor\b|\badminUiPermissionsKnown\b/, 'probes the removed permission list'],
  [/\badmin_console_areas\b/, 'reads the removed navigation switch'],
  [/\badminNavItems\b|\badminNavGroups\b|\badminPermissionRegistry\b/, 'imports the removed navigation'],
];

describe('the console reads no permission list', () => {
  const sources = walk(SRC_DIR);

  it('scans the admin sources', () => {
    expect(sources.some((path) => path.endsWith(join('pages', 'admin', 'AdminNav.tsx')))).toBe(true);
  });

  it('finds no reader of the removed list, switch or navigation', () => {
    const hits: string[] = [];
    for (const path of sources) {
      const text = readFileSync(path, 'utf8');
      for (const [pattern, why] of FORBIDDEN) {
        if (pattern.test(text)) hits.push(`${relative(SRC_DIR, path)} ${why}`);
      }
    }
    expect(hits).toEqual([]);
  });

  it('would catch a reader', () => {
    expect(FORBIDDEN.some(([pattern]) => pattern.test('window.admin_ui_config?.permissions'))).toBe(true);
  });
});
