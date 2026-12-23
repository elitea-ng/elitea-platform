/**
 * The gate for #3962: nothing reads the build-time public project id except
 * the one hook that prefers the server's value (and the runtime-config files
 * that define it). Two direct readers, a menu on one and a page on the other,
 * were what let Settings > Environment disagree with itself.
 *
 * This test scans the source for the config key and for the Vite variable; a
 * new direct read fails here with the file named. Ask `usePublicProjectId`,
 * `useIsPublicProject` or `usePublicProjectStatus` instead.
 */
import { readdirSync, readFileSync, statSync } from 'node:fs';
import { join, relative, sep } from 'node:path';

import { describe, expect, it } from 'vitest';

const SRC = join(__dirname, '..', '..', '..');

/** Files allowed to name the key: the hook, the config that defines it, and the desktop host that writes it. */
const ALLOWED = new Set(
  [
    'shared/lib/hooks/usePublicProjectId.ts',
    'shared/config/schema.ts',
    'shared/config/sources.ts',
    'shared/desktop/deploymentConfig.ts',
    'entries/desktop/devHarness.tsx',
  ].map((path) => path.split('/').join(sep)),
);

const READ = /vite_public_project_id|VITE_PUBLIC_PROJECT_ID/;

/**
 * A project id compared with, or defined as, the word 'public'. Project ids are numbers; the public project is the
 * one the server names (`usePublicProjectId`). Two editors compared `entity_meta.project_id` with the string 'public'
 * and so never saw a public entity (issue 3962).
 */
const HARD_CODED = /PUBLIC_PROJECT_ID\s*=\s*['"]public['"]|project_?id\w*\s*[!=]==?\s*['"]public['"]|['"]public['"]\s*[!=]==?\s*\w*\.?project_?id/i;

function sourceFiles(dir: string): string[] {
  return readdirSync(dir).flatMap((name) => {
    const path = join(dir, name);
    if (statSync(path).isDirectory()) return name === 'generated' ? [] : sourceFiles(path);
    return /\.(ts|tsx)$/.test(name) && !/\.(test|spec)\.tsx?$/.test(name) && !path.includes(`${sep}__tests__${sep}`) ? [path] : [];
  });
}

/** Strips comments, so prose that mentions the key does not count as a read. */
function code(text: string): string {
  return text.replace(/\/\*[\s\S]*?\*\//g, '').replace(/^\s*\/\/.*$/gm, '');
}

describe('the build-time public project id has one reader', () => {
  it('is named only by the shared hook and the config that defines it', () => {
    const offenders = sourceFiles(SRC)
      .map((path) => relative(SRC, path))
      .filter((path) => !ALLOWED.has(path))
      .filter((path) => READ.test(code(readFileSync(join(SRC, path), 'utf8'))));
    expect(offenders, 'use usePublicProjectId / useIsPublicProject / usePublicProjectStatus instead').toEqual([]);
  });

  it('has no hard-coded \'public\' project id anywhere', () => {
    const offenders = sourceFiles(SRC)
      .map((path) => relative(SRC, path))
      .filter((path) => HARD_CODED.test(code(readFileSync(join(SRC, path), 'utf8'))));
    expect(offenders, 'ask usePublicProjectId / useEntityProject: the public project is a number the server names').toEqual([]);
  });

  it('catches a hard-coded id (the scan is not blind)', () => {
    expect(HARD_CODED.test(code("export const PUBLIC_PROJECT_ID = 'public';"))).toBe(true);
    expect(HARD_CODED.test(code("return agent?.entity_meta?.project_id === 'public';"))).toBe(true);
    expect(HARD_CODED.test(code("if (projectId !== \"public\") return;"))).toBe(true);
    expect(HARD_CODED.test(code("if ('public' === entity.projectId) return;"))).toBe(true);
    expect(HARD_CODED.test(code("// project_id === 'public' was the old test\nconst scope = 'public';"))).toBe(false);
  });

  it('catches a read (the scan is not blind)', () => {
    expect(READ.test(code("const id = config.config.vite_public_project_id;"))).toBe(true);
    expect(READ.test(code("const id = import.meta.env.VITE_PUBLIC_PROJECT_ID;"))).toBe(true);
    expect(READ.test(code("// vite_public_project_id is the fallback\n/* VITE_PUBLIC_PROJECT_ID */"))).toBe(false);
  });
});
