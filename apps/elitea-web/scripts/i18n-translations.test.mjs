import { describe, expect, it } from 'vitest';

import { readPart, tokens } from './i18n-translations.mjs';

const piece = [
  { key: 'a', english: 'Delete {{name}}?' },
  { key: 'b', english: 'One\ntwo <0>here</0>' },
];

describe('i18n-translations', () => {
  it('takes a complete part and restores line breaks', () => {
    const { done, problems } = readPart(piece, '1\t{{name}} löschen?\n2\tEins\\nzwei <0>hier</0>\n');
    expect(problems).toEqual([]);
    expect(done.get('2')).toBe('Eins\nzwei <0>hier</0>');
  });

  it('refuses a missing line, a renamed placeholder and a lost tag', () => {
    expect(readPart(piece, '1\t{{name}} löschen?\n').problems).toHaveLength(2);
    expect(readPart(piece, '1\t{{Name}} löschen?\n2\tEins hier\n').problems).toHaveLength(2);
  });

  it('keeps the space that joins a text to what follows it', () => {
    const { done } = readPart([{ key: 'a', english: 'Errors found. ' }], '1\tFehler gefunden.\n');
    expect(done.get('1')).toBe('Fehler gefunden. ');
  });

  it('compares placeholders and tags in any order', () => {
    expect(tokens('{{a}} of {{ b }}')).toBe(tokens('{{b}} / {{a}}'));
    expect(tokens('{product}')).not.toBe(tokens('{produkt}'));
  });
});
