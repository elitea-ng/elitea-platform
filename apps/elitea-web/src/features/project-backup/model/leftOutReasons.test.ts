import { readFileSync, readdirSync } from 'node:fs';
import { resolve } from 'node:path';

import { describe, expect, it } from 'vitest';

import { LEFT_OUT_TYPES, leftOutReasonText } from './leftOutReasons';

/** The docs page lists every type the server leaves out; a server test keeps that table equal to the server's list. */
/** The tests run from apps/elitea-web. */
const PAGE = resolve(process.cwd(), '../elitea-docs/src/content/docs/how-tos/administration/back-up-and-restore-a-project.mdx');
const LOCALES = resolve(process.cwd(), 'src/shared/i18n');

function reviewedList(): Map<string, string> {
  const page = readFileSync(PAGE, 'utf8');
  const start = page.indexOf('| Type | Why it is left out |');
  expect(start, 'the table of left-out types is on the docs page').toBeGreaterThan(-1);
  const table = page.slice(start).split('\n\n')[0] ?? '';
  const rows = [...table.matchAll(/^\| `([^`]+)` \| (.+) \|$/gm)];
  return new Map(rows.map((row) => [row[1] ?? '', row[2] ?? '']));
}

describe('why a backup leaves a type out', () => {
  const reviewed = reviewedList();

  it('reads the reviewed list of the server', () => {
    expect(reviewed.size).toBeGreaterThan(40);
  });

  it('has a text for every type of the reviewed list, equal to the server text in English', () => {
    for (const [type, reason] of reviewed) {
      expect(LEFT_OUT_TYPES, `no text for the left-out type ${type}`).toContain(type);
      expect(leftOutReasonText({ type, code: `left_out_${type.replaceAll('.', '_')}` }), type).toBe(reason);
    }
    expect(LEFT_OUT_TYPES.length).toBe(reviewed.size);
  });

  it('keeps the server text for a type this build does not know', () => {
    expect(leftOutReasonText({ type: 'a_type_of_a_later_server', code: 'left_out_a_type_of_a_later_server' })).toBeUndefined();
  });

  it('is translated in every language', () => {
    const keys = [...reviewed.keys()].map((type) => `projectBackup.leftOut.reason.${type.replace('.', '_')}`);
    for (const file of readdirSync(LOCALES).filter((name) => /^[a-z]{2}(-[A-Za-z]{2})?\.json$/.test(name))) {
      const texts = JSON.parse(readFileSync(resolve(LOCALES, file), 'utf8')) as Record<string, string>;
      for (const key of keys) expect(texts[key], `${file} has no ${key}`).toBeTruthy();
    }
  });
});
