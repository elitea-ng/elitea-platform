import { readFileSync, readdirSync } from 'node:fs';
import { resolve } from 'node:path';

import { describe, expect, it } from 'vitest';

/** The tests run from apps/elitea-web. */
const DIR = resolve(process.cwd(), 'src/shared/i18n');

describe('the catalogue files', () => {
  it('hold no text that starts with its own key or contains a tab (an import with a wrong column layout)', () => {
    for (const file of readdirSync(DIR).filter((name) => name.endsWith('.json'))) {
      const texts = JSON.parse(readFileSync(resolve(DIR, file), 'utf8')) as Record<string, unknown>;
      for (const [key, value] of Object.entries(texts)) {
        if (typeof value !== 'string') continue;
        expect(value.startsWith(`${key}\t`) || value.includes('\t'), `${file}: ${key} holds a tab`).toBe(false);
      }
    }
  });
});
