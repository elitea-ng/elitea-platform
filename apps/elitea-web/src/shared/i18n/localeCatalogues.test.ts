// @vitest-environment node
/**
 * The 18 other languages ship folded into a tree, as English does (#4858):
 * `vite.config.ts`'s `compactI18nCatalogue` runs `nestCatalogue` over every
 * `src/shared/i18n/<lang>.json` in the build, and the app adds each one to
 * i18next with `addResourceBundle` (`./locales.ts`). The unit tests read the
 * flat files, so this test runs the build's own transform over the real files
 * and answers one question for every language: does every key of every
 * catalogue of that language resolve to the same string from the folded tree
 * as from the flat file it came from?
 */
import { gzipSync } from 'node:zlib';

import i18next from 'i18next';
import type { Plugin } from 'vite';
import { describe, expect, it } from 'vitest';

import { compactI18nCatalogue } from '../../../vite.config';

import { LOCALES } from './locales';
import { ADMIN_OMITTED_PREFIXES, APP_OMITTED_PREFIXES, omitPrefixes } from './targetCatalogue';

type Flat = Record<string, string>;

/** Every catalogue file of the app, by path: the shared ones and the routes' own. */
const FILES = import.meta.glob<Flat>('../../**/i18n/*.json', { eager: true, import: 'default' });
const RAW = import.meta.glob<string>('../../**/i18n/*.json', { eager: true, import: 'default', query: '?raw' });

const sharedPath = (locale: string): string => `./${locale}.json`;
const nameOf = (path: string): string => path.slice(path.lastIndexOf('/') + 1);

/** The files the app loads for `locale`, in the order `locales.ts` loads them. */
function filesOf(locale: string): string[] {
  return Object.keys(FILES).filter((path) => nameOf(path) === `${locale}.json` || nameOf(path).startsWith(`${locale}.`));
}

/** What the build ships for a shared catalogue: the plugin's own transform, parsed back. */
function built(path: string, omitted: readonly string[]): unknown {
  const plugin = compactI18nCatalogue(omitted) as Plugin;
  const transform = plugin.transform as (this: { error: (message: string) => never }, code: string, id: string) => { code: string } | null;
  const result = transform.call(
    {
      error: (message: string) => {
        throw new Error(message);
      },
    },
    RAW[path] as string,
    path.startsWith('./') ? `/src/shared/i18n/${path.slice(2)}` : path.replace('../../', '/src/'),
  );
  if (result === null) throw new Error(`${path}: the build leaves this file alone`);
  return JSON.parse(result.code);
}

async function instance(locale: string, bundles: object[]): Promise<typeof i18next> {
  const created = i18next.createInstance();
  await created.init({
    lng: 'en',
    fallbackLng: 'en',
    resources: { en: { translation: {} } },
    interpolation: { escapeValue: false },
    returnEmptyString: false,
  });
  // As `applyLocale` does it, then the language is switched.
  for (const bundle of bundles) created.addResourceBundle(locale, 'translation', bundle, true, false);
  await created.changeLanguage(locale);
  return created;
}

describe.each([
  ['the app', APP_OMITTED_PREFIXES],
  ['the console', ADMIN_OMITTED_PREFIXES],
] as const)('every language, as %s ships it', (_target, omitted) => {
  it.each(LOCALES.map(({ code }) => code))('%s: every key resolves as it does from the flat files', async (locale) => {
    const files = filesOf(locale);
    expect(files, `${locale} has a shared catalogue`).toContain(sharedPath(locale));

    const shared = (path: string): boolean => path === sharedPath(locale);
    const flatBundles = files.map((path) => (shared(path) ? omitPrefixes(FILES[path] as Flat, omitted) : (FILES[path] as Flat)));
    const shipped = files.map((path) => (shared(path) ? (built(path, omitted) as object) : (FILES[path] as Flat)));

    const before = await instance(locale, flatBundles);
    const after = await instance(locale, shipped);

    let checked = 0;
    files.forEach((path, index) => {
      for (const [key, value] of Object.entries(flatBundles[index] as Flat)) {
        const answer = after.t(key, { defaultValue: '\u0000missing' });
        // The answer the flat files gave...
        expect(answer, `${locale}: ${key}`).toBe(before.t(key, { defaultValue: '\u0000missing' }));
        // ...and, for a shared catalogue, the string the file holds for it.
        if (shared(path)) expect(answer, `${locale}: ${key} is its own string`).toBe(value);
        checked++;
      }
    });
    expect(checked).toBeGreaterThan(1000);
  });
});

describe('what the folding saves', () => {
  it('makes every other language smaller, raw and gzipped', () => {
    for (const { code } of LOCALES) {
      const path = sharedPath(code);
      const flat = JSON.stringify(JSON.parse(RAW[path] as string));
      const folded = JSON.stringify(built(path, []));
      expect(folded.length, `${code} raw`).toBeLessThan(flat.length);
      expect(gzipSync(folded).length, `${code} gzip`).toBeLessThan(gzipSync(flat).length);
    }
  });
});
