/**
 * The page tree's filter and keyboard, deep links and version labels
 * (issue 3984).
 */
import { describe, expect, it } from 'vitest';

import { fuzzyScore } from '@/shared/lib/fuzzyScore';

import { filterWikiTree } from './fuzzyMatch';
import { initialCollapsed, neighbours, treeKeyAction, visibleRows } from './treeRows';
import { parseWikiLink, wikiLinkUrl } from './wikiLink';
import { buildWikiTree } from './wikiTree';
import { openVersion, versionOptions } from './wikiVersions';

const TREE = buildWikiTree({
  wikiId: 'w',
  pages: [
    'w/wiki_pages/README.md',
    'w/wiki_pages/architecture/router.md',
    'w/wiki_pages/architecture/request-flow.md',
    'w/wiki_pages/operations/deploy.md',
  ],
});

describe('fuzzyScore', () => {
  it('matches characters in order, ignoring case and accents', () => {
    expect(fuzzyScore('rqfl', 'Request Flow')).not.toBeNull();
    expect(fuzzyScore('resume', 'Résumé')).not.toBeNull();
    expect(fuzzyScore('flr', 'Request Flow')).toBeNull();
    expect(fuzzyScore('', 'anything')).toBe(0);
  });

  it('ranks a word-start run above a scattered match', () => {
    expect(fuzzyScore('router', 'Router') ?? 0).toBeGreaterThan(fuzzyScore('router', 'Request handling outer') ?? 0);
  });
});

describe('filterWikiTree', () => {
  it('keeps matching pages and drops empty sections', () => {
    const shown = filterWikiTree(TREE, 'deploy', 'Overview');
    expect(shown.order.map((p) => p.id)).toEqual(['operations/deploy']);
    expect(shown.overview).toBeNull();
  });

  it('keeps a whole section when its title matches', () => {
    expect(filterWikiTree(TREE, 'archi', 'Overview').order.map((p) => p.id)).toEqual([
      'architecture/router',
      'architecture/request-flow',
    ]);
  });

  it('matches the overview by its shown title', () => {
    expect(filterWikiTree(TREE, 'overv', 'Overview').overview?.id).toBe('README');
  });
});

describe('tree keyboard', () => {
  const rows = visibleRows(TREE, new Set());
  // README, [architecture], router, request-flow, [operations], deploy
  it('lists the overview, then each section and its pages', () => {
    expect(rows.map((r) => (r.kind === 'section' ? `[${r.section.id}]` : r.page.id))).toEqual([
      'README',
      '[architecture]',
      'architecture/router',
      'architecture/request-flow',
      '[operations]',
      'operations/deploy',
    ]);
  });

  it('moves with the arrows and stops at the ends', () => {
    expect(treeKeyAction('ArrowDown', rows, 0)).toEqual({ type: 'focus', index: 1 });
    expect(treeKeyAction('ArrowUp', rows, 0)).toBeNull();
    expect(treeKeyAction('ArrowDown', rows, 5)).toBeNull();
  });

  it('collapses and expands a section, and steps from a page to its section', () => {
    expect(treeKeyAction('ArrowLeft', rows, 1)).toEqual({ type: 'toggle', sectionId: 'architecture', expand: false });
    expect(treeKeyAction('ArrowLeft', rows, 3)).toEqual({ type: 'focus', index: 1 });
    expect(treeKeyAction('ArrowRight', rows, 1)).toEqual({ type: 'focus', index: 2 });
    const collapsed = visibleRows(TREE, new Set(['architecture']));
    expect(collapsed).toHaveLength(4);
    expect(treeKeyAction('ArrowRight', collapsed, 1)).toEqual({
      type: 'toggle',
      sectionId: 'architecture',
      expand: true,
    });
  });

  it('opens a page with Enter', () => {
    expect(treeKeyAction('Enter', rows, 2)).toMatchObject({ type: 'open', page: { id: 'architecture/router' } });
    expect(treeKeyAction('x', rows, 2)).toBeNull();
  });

  it('expands everything on a small wiki, only the open section on a big one', () => {
    expect(initialCollapsed(TREE, null).size).toBe(0);
    const big = buildWikiTree({
      wikiId: 'w',
      pages: Array.from({ length: 201 }, (_, i) => `w/wiki_pages/s${String(i % 3)}/p${String(i)}.md`),
    });
    expect([...initialCollapsed(big, 's1/p1')].sort()).toEqual(['s0', 's2']);
  });

  it('finds the previous and next page in reading order', () => {
    const { previous, next } = neighbours(TREE, 'architecture/request-flow');
    expect(previous?.id).toBe('architecture/router');
    expect(next?.id).toBe('operations/deploy');
    expect(neighbours(TREE, 'README').previous).toBeNull();
  });
});

describe('deep links', () => {
  it('reads the page and the heading slug', () => {
    expect(parseWikiLink('architecture/router', '#notes')).toEqual({ page: 'architecture/router', slug: 'notes' });
    expect(parseWikiLink(2024, '')).toEqual({ page: '2024', slug: null });
    expect(parseWikiLink(undefined, '%D0%BE%D0%B1%D0%B7%D0%BE%D1%80')).toEqual({ page: null, slug: 'обзор' });
    expect(parseWikiLink('', '%E0%A4%A')).toEqual({ page: null, slug: '%E0%A4%A' });
  });

  it('round-trips through a URL', () => {
    const url = wikiLinkUrl('https://host/app/deepwiki/9?project_id=1', { page: 'a/b', slug: 'обзор' });
    expect(url).toBe('https://host/app/deepwiki/9?project_id=1&page=a%2Fb#%D0%BE%D0%B1%D0%B7%D0%BE%D1%80');
    const parsed = new URL(url);
    expect(parseWikiLink(parsed.searchParams.get('page'), parsed.hash)).toEqual({ page: 'a/b', slug: 'обзор' });
  });
});

describe('versions', () => {
  const OLD = {
    wiki_id: 'w',
    wiki_version_id: 'v1',
    created_at: '2026-12-15T09:05:00+00:00',
    commit_hash: 'aaaaaaaa1111',
  };
  const NEW = {
    wiki_id: 'w',
    wiki_version_id: 'v2',
    created_at: '2026-12-16T14:02:00+00:00',
    commit_hash: '1a2b3c4d5e6f',
  };

  it('labels newest first as time · sha8, the newest as Latest', () => {
    expect(
      versionOptions([OLD, NEW], { locale: 'en-US', timeZone: 'UTC' }).map((o) => [o.id, o.label, o.latest]),
    ).toEqual([
      ['v2', 'Dec 16, 14:02 · 1a2b3c4d', true],
      ['v1', 'Dec 15, 09:05 · aaaaaaaa', false],
    ]);
  });

  it('falls back to the title for a manifest with no time', () => {
    expect(versionOptions([{ wiki_id: 'w', wiki_title: 'Wiki' }])[0]?.label).toBe('Wiki');
  });

  it('opens the remembered version while it is listed, else the newest', () => {
    expect(openVersion([OLD, NEW], 'v1')).toBe(OLD);
    expect(openVersion([OLD, NEW], 'gone')).toBe(NEW);
    expect(openVersion([OLD, NEW], null)).toBe(NEW);
    // A choice stored before versions were remembered by version id.
    expect(openVersion([OLD], 'w')).toBe(OLD);
  });
});
