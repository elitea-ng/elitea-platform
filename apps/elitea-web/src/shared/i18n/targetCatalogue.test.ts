import { readdirSync, readFileSync } from 'node:fs';
import { join } from 'node:path';

import { describe, expect, it } from 'vitest';

import en from './en.json';
import { ADMIN_OMITTED_PREFIXES, APP_OMITTED_PREFIXES, omitPrefixes, omittedPrefixesFor, omittedPrefixIn } from './targetCatalogue';

describe('omitPrefixes', () => {
  it('leaves out the keys under a prefix and keeps a neighbour with a longer name', () => {
    const flat = { 'features.agents.a': 'A', 'features.agentsList.b': 'B', 'pages.admin.c': 'C' };
    expect(omitPrefixes(flat, ['features.agents'])).toEqual({ 'features.agentsList.b': 'B', 'pages.admin.c': 'C' });
  });

  it('names only groups that exist, and keeps every admin text', () => {
    const flat: Record<string, string> = en;
    for (const prefix of ADMIN_OMITTED_PREFIXES) {
      expect(Object.keys(flat).some((key) => key.startsWith(`${prefix}.`)), prefix).toBe(true);
    }
    const isAdmin = (key: string): boolean => key.startsWith('pages.admin.');
    const kept = Object.keys(omitPrefixes(flat, ADMIN_OMITTED_PREFIXES));
    expect(kept.filter(isAdmin)).toEqual(Object.keys(flat).filter(isAdmin));
  });
});

describe('omittedPrefixIn', () => {
  const prefixes = ['features.agents'];

  it.each([
    ["t('features.agents.title', 'Title')"],
    ['t(`features.agents.${key}`, key)'],
    ["const PREFIX = 'features.agents';"],
  ])('finds the group in %s', (code) => {
    expect(omittedPrefixIn(code, prefixes)).toBe('features.agents');
  });

  it.each([
    ["t('features.agentsList.title', 'Title')"],
    ["from '@/features/agents'"],
    ["// see 'features.agents.title'"],
    ['/**\n * the source strings (`features.agents.\n * title`)\n */'],
  ])('lets %s pass', (code) => {
    expect(omittedPrefixIn(code, prefixes)).toBeUndefined();
  });

  it('finds the group in code below a comment that names it', () => {
    expect(omittedPrefixIn("// 'features.agents.title'\nt('features.agents.title', 'Title')", prefixes)).toBe(
      'features.agents',
    );
  });
});

const inGroup = (key: string, prefixes: readonly string[]): boolean => prefixes.some((prefix) => key.startsWith(`${prefix}.`));

/** Every non-test source file under `dir`, as `[path, code]`. */
function sources(dir: string): Array<[string, string]> {
  return readdirSync(dir, { withFileTypes: true }).flatMap((entry) => {
    const path = join(dir, entry.name);
    if (entry.isDirectory()) return entry.name === 'generated' ? [] : sources(path);
    return /\.tsx?$/.test(entry.name) && !/\.(test|stories)\.tsx?$/.test(entry.name) ? [[path, readFileSync(path, 'utf8')] as [string, string]] : [];
  });
}

describe('the two targets', () => {
  const flat: Record<string, string> = en;

  it('leave out different groups, so every text is in at least one target and none is lost', () => {
    const app = omittedPrefixesFor('app');
    const admin = omittedPrefixesFor('admin');
    expect(app).toBe(APP_OMITTED_PREFIXES);
    expect(admin).toBe(ADMIN_OMITTED_PREFIXES);
    expect(omittedPrefixesFor('desktop')).toBe(APP_OMITTED_PREFIXES);
    for (const key of Object.keys(flat)) expect(inGroup(key, app) && inGroup(key, admin), key).toBe(false);
  });

  it('name console groups that exist', () => {
    for (const prefix of APP_OMITTED_PREFIXES) {
      expect(Object.keys(flat).some((key) => key.startsWith(`${prefix}.`)), prefix).toBe(true);
    }
  });

  it('keep every text the main app names: only the console names the groups the app leaves out', () => {
    const outside = sources(join(process.cwd(), 'src'))
      .filter(([path]) => !/\/src\/(pages\/admin|entries\/admin)\/|i18n\/targetCatalogue\.ts$/.test(path))
      .filter(([, code]) => omittedPrefixIn(code, APP_OMITTED_PREFIXES) !== undefined)
      .map(([path]) => path);
    expect(outside).toEqual([]);
  });

  it('keep every text the console names: no file of the console names a group it leaves out', () => {
    const named = sources(join(process.cwd(), 'src'))
      .filter(([path]) => /\/src\/(pages\/admin|entries\/admin)\//.test(path))
      .filter(([, code]) => omittedPrefixIn(code, ADMIN_OMITTED_PREFIXES) !== undefined)
      .map(([path]) => path);
    expect(named).toEqual([]);
  });
});
