/**
 * The console's page names and the plain words that find a page (issues 4614,
 * 4615): every one is in every language, so no menu label falls back to
 * English, and every page has its words. The names are collected from the code
 * that draws them, so a page added to the table is held to this at once.
 */
import { readdirSync, readFileSync } from 'node:fs';
import { join } from 'node:path';

import { describe, expect, it, vi } from 'vitest';

import { i18n } from '@/shared/i18n';

import { adminConsoleNavAreas, adminConsoleNavItems } from './adminConsoleAreas';
import { pageSynonymLines, pageSynonyms } from './adminPageSynonyms';
import { adminWorkViews } from './adminWorkViews';

const I18N_DIR = join(process.cwd(), 'src/shared/i18n');
/** The language catalogues: `de.json`, `fr-CA.json`; not `en.json` and not a route catalogue (`de.desktop.json`). */
const LANGUAGES = readdirSync(I18N_DIR)
  .filter((name) => /^[a-z]{2}(-[A-Za-z]{2,4})?\.json$/u.test(name) && name !== 'en.json')
  .map((name) => name.replace(/\.json$/u, ''));

function catalogue(code: string): Record<string, string> {
  return JSON.parse(readFileSync(join(I18N_DIR, `${code}.json`), 'utf8')) as Record<string, string>;
}

/** The keys the menu and the search draw their page names and words from, as the code asks for them. */
function pageKeys(): string[] {
  const asked = new Set<string>();
  const spy = vi.spyOn(i18n, 't').mockImplementation(((key: string, options?: { defaultValue?: string }) => {
    asked.add(key);
    return options?.defaultValue ?? key;
  }) as never);
  try {
    adminConsoleNavAreas();
    adminWorkViews();
    pageSynonymLines();
  } finally {
    spy.mockRestore();
  }
  return [...asked].sort();
}

describe('the console labels', () => {
  it('has the languages it should', () => {
    expect(LANGUAGES.length).toBeGreaterThanOrEqual(18);
  });

  it('gives every page, area and synonym line a label key', () => {
    const keys = pageKeys();
    expect(keys.filter((key) => key.startsWith('pages.admin.console.synonyms.')).length).toBe(adminConsoleNavItems().length);
  });

  for (const code of LANGUAGES) {
    it(`${code}: no menu label, area label or synonym line is missing`, () => {
      const messages = catalogue(code);
      const missing = pageKeys().filter((key) => typeof messages[key] !== 'string' || messages[key].trim() === '');
      expect(missing).toEqual([]);
    });
  }

  it('has plain words for every page', () => {
    const lines = pageSynonymLines();
    for (const entry of adminConsoleNavItems()) {
      expect(pageSynonyms(entry.id, lines).length, entry.id).toBeGreaterThanOrEqual(2);
    }
  });
});
