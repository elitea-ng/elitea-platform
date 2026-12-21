import { afterEach, describe, expect, it } from 'vitest';

import { clearNamespace } from '@/shared/lib/storage';

import { installWebStorageShim } from '../../test/webstorage';
import { RECENT_LIMIT, readRecent, rememberRecent } from './adminPaletteRecent';
import type { PaletteEntry } from './adminPaletteTypes';

installWebStorageShim();

afterEach(() => {
  window.localStorage.clear();
});

function page(id: string): PaletteEntry {
  return { key: `page:${id}`, group: 'pages', label: id, detail: 'People and access', gate: id, target: { to: `/${id}` } };
}

describe('the palette recent list', () => {
  it('keeps the newest first and a row once', () => {
    rememberRecent('7', page('users'));
    rememberRecent('7', page('access'));
    rememberRecent('7', page('users'));
    expect(readRecent('7').map((entry) => entry.key)).toEqual(['page:users', 'page:access']);
  });

  it('caps the list at 8', () => {
    for (let n = 0; n < 12; n += 1) rememberRecent('7', page(`p${String(n)}`));
    const recent = readRecent('7');
    expect(recent).toHaveLength(RECENT_LIMIT);
    expect(recent[0]?.key).toBe('page:p11');
    expect(recent.at(-1)?.key).toBe('page:p4');
  });

  it('keeps one list per user id', () => {
    rememberRecent('7', page('users'));
    expect(readRecent('8')).toEqual([]);
    expect(readRecent(undefined)).toEqual([]);
    expect(rememberRecent(undefined, page('users'))).toEqual([]);
  });

  it('stores an entity by its key and label only, never the second line', () => {
    rememberRecent('7', {
      key: 'users:12',
      group: 'users',
      label: 'Ada Lovelace',
      detail: 'ada@example.test',
      gate: 'users',
      target: { to: '/users', search: { q: 'Ada Lovelace' } },
    });
    const raw = window.localStorage.getItem('el.admin.palette.recent.7') ?? '';
    expect(raw).not.toContain('ada@example.test');
    expect(readRecent('7')[0]).toMatchObject({ key: 'users:12', label: 'Ada Lovelace', target: { to: '/users', search: { q: 'Ada Lovelace' } } });
  });

  it('is cleared with the rest of the namespace on sign-out', () => {
    rememberRecent('7', page('users'));
    clearNamespace();
    expect(readRecent('7')).toEqual([]);
  });

  it('reads a corrupt record as empty', () => {
    window.localStorage.setItem('el.admin.palette.recent.7', '{not json');
    expect(readRecent('7')).toEqual([]);
    window.localStorage.setItem('el.admin.palette.recent.7', JSON.stringify([{ key: 1 }, 'x', { key: 'a', group: 'nope' }]));
    expect(readRecent('7')).toEqual([]);
  });
});
