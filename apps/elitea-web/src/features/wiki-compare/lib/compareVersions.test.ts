/**
 * Two wiki versions, page by page (issue 3994 L2): pages are matched by their
 * path under `wiki_pages/` whatever version folder holds them, and read from
 * the older version to the newer one.
 */
import { describe, expect, it } from 'vitest';

import type { WikiManifest } from '@/entities/wiki';

import { orderVersions, pageIdOf, pageStatus, pairPages, statusCounts, versionPages } from './compareVersions';

const OLD: WikiManifest = {
  wiki_id: 'acme--svc--main',
  wiki_version_id: 'v1',
  created_at: '2026-12-01T10:00:00Z',
  schema_version: 3,
  pages: [
    { key: 'acme--svc--main/versions/v1/wiki_pages/README.md', kind: 'index', title: 'Overview' },
    { key: 'acme--svc--main/versions/v1/wiki_pages/arch/router.md', title: 'Router' },
    { key: 'acme--svc--main/versions/v1/wiki_pages/arch/legacy.md', title: 'Legacy' },
  ],
};
const NEW: WikiManifest = {
  wiki_id: 'acme--svc--main',
  wiki_version_id: 'v2',
  created_at: '2026-12-10T10:00:00Z',
  schema_version: 3,
  pages: [
    { key: 'acme--svc--main/versions/v2/wiki_pages/README.md', kind: 'index', title: 'Overview' },
    { key: 'acme--svc--main/versions/v2/wiki_pages/arch/router.md', title: 'Router' },
    { key: 'acme--svc--main/versions/v2/wiki_pages/arch/storage.md', title: 'Storage' },
    { key: 'acme--svc--main/versions/v2/wiki_pages/arch/broken.md', title: 'Broken', status: 'failed' },
  ],
};

describe('pageIdOf', () => {
  it('is the path under wiki_pages without .md, whichever folder holds it', () => {
    expect(pageIdOf('acme--svc--main/versions/v2/wiki_pages/arch/router.md')).toBe('arch/router');
    expect(pageIdOf('wiki_pages/arch/router.md')).toBe('arch/router');
    expect(pageIdOf('notes.md')).toBe('notes');
  });
});

describe('versionPages', () => {
  it('reads v3 descriptions and v2 keys, skipping failed and empty entries and repeats', () => {
    expect(versionPages(NEW).map((page) => page.id)).toEqual(['README', 'arch/router', 'arch/storage']);
    const v2: WikiManifest = { pages: ['wiki_pages/a/b-c.md', '', 'wiki_pages/a/b-c.md'] };
    expect(versionPages(v2)).toEqual([{ id: 'a/b-c', title: 'b c', key: 'wiki_pages/a/b-c.md' }]);
    expect(versionPages({})).toEqual([]);
  });
});

describe('pairPages', () => {
  it('lists the newer version in order, then what it removed', () => {
    const pairs = pairPages(versionPages(OLD), versionPages(NEW));
    expect(pairs.map((pair) => [pair.id, pair.fromKey !== null, pair.toKey !== null])).toEqual([
      ['README', true, true],
      ['arch/router', true, true],
      ['arch/storage', false, true],
      ['arch/legacy', true, false],
    ]);
  });
});

describe('pageStatus', () => {
  const both = { id: 'a', title: 'A', fromKey: 'x', toKey: 'y' };
  it('is added or removed without reading a body', () => {
    expect(pageStatus({ ...both, fromKey: null }, undefined, undefined)).toBe('added');
    expect(pageStatus({ ...both, toKey: null }, undefined, undefined)).toBe('removed');
  });
  it('waits for both bodies, then compares them', () => {
    expect(pageStatus(both, 'a', undefined)).toBe('pending');
    expect(pageStatus(both, 'a', null)).toBe('unreadable');
    expect(pageStatus(both, 'a', 'a')).toBe('unchanged');
    expect(pageStatus(both, 'a', 'b')).toBe('changed');
  });
  it('counts each status', () => {
    expect(statusCounts(['added', 'changed', 'changed', 'pending'])).toMatchObject({ added: 1, changed: 2, pending: 1, removed: 0 });
  });
});

describe('orderVersions', () => {
  it('reads from the older to the newer, whichever is open', () => {
    expect(orderVersions(NEW, OLD)).toEqual({ from: OLD, to: NEW });
    expect(orderVersions(OLD, NEW)).toEqual({ from: OLD, to: NEW });
  });
  it('keeps the given order when a version has no time', () => {
    const undated: WikiManifest = { wiki_version_id: 'x' };
    expect(orderVersions(undated, NEW)).toEqual({ from: undated, to: NEW });
  });
});
