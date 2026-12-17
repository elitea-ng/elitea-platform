/**
 * The client-side search index (issue 3988): ranking, prefix on the last
 * word, accent and case folding, multi-word AND, and the reset a new version
 * needs.
 */
import { describe, expect, it } from 'vitest';

import type { SearchSection } from './pageSections';
import { createSearchIndex } from './searchIndex';

function section(over: Partial<SearchSection>): SearchSection {
  return { pageId: 'p', pageTitle: 'Page', path: [], slug: null, heading: '', text: '', ...over };
}

const SECTIONS: SearchSection[] = [
  section({ pageId: 'arch/router', pageTitle: 'Router', slug: 'routing', heading: 'Routing', path: ['Architecture', 'Routing'], text: 'The router matches each path to a handler.' }),
  section({ pageId: 'arch/storage', pageTitle: 'Storage', slug: 'cache', heading: 'Cache', text: 'Entries are cached; the router never reads them.' }),
  section({ pageId: 'ops/deploy', pageTitle: 'Déploiement', slug: 'resume', heading: 'Résumé', text: 'Le déploiement se fait en une étape.' }),
];

function indexed() {
  const index = createSearchIndex();
  index.add(SECTIONS);
  return index;
}

describe('createSearchIndex', () => {
  it('ranks a hit in the heading above one in the text', () => {
    const hits = indexed().query('routing', 10);
    expect(hits.map((hit) => hit.pageId)).toEqual(['arch/router']);
    const router = indexed().query('router', 10);
    // Both sections say "router"; the one whose page and heading are about it ranks first.
    expect(router.map((hit) => hit.pageId)).toEqual(['arch/router', 'arch/storage']);
  });

  it('matches the LAST word as a prefix, and the others whole', () => {
    expect(indexed().query('rout', 10).map((hit) => hit.pageId)).toEqual(['arch/router', 'arch/storage']);
    // `rout` is not a whole word anywhere, so as a non-last word it matches nothing.
    expect(indexed().query('rout handler', 10)).toEqual([]);
    expect(indexed().query('router hand', 10).map((hit) => hit.pageId)).toEqual(['arch/router']);
  });

  it('folds accents and case both ways', () => {
    expect(indexed().query('DEPLOIEMENT', 10).map((hit) => hit.pageId)).toEqual(['ops/deploy']);
    expect(indexed().query('résumé', 10).map((hit) => hit.slug)).toEqual(['resume']);
    expect(indexed().query('resume', 10).map((hit) => hit.slug)).toEqual(['resume']);
  });

  it('needs every word (AND), in any order', () => {
    expect(indexed().query('cached router', 10).map((hit) => hit.pageId)).toEqual(['arch/storage']);
    expect(indexed().query('router cached', 10).map((hit) => hit.pageId)).toEqual(['arch/storage']);
    expect(indexed().query('router étape', 10)).toEqual([]);
  });

  it('carries the heading path, the slug, the query words and a marked snippet', () => {
    const [hit] = indexed().query('handler', 10);
    expect(hit).toMatchObject({ path: ['Architecture', 'Routing'], slug: 'routing', words: ['handler'] });
    expect(hit?.snippet.filter((part) => part.mark).map((part) => part.text)).toEqual(['handler']);
  });

  it('honours the limit and answers nothing for an empty query', () => {
    expect(indexed().query('router', 1)).toHaveLength(1);
    expect(indexed().query('  ', 10)).toEqual([]);
  });

  it('forgets everything on clear (a new version is indexed from scratch)', () => {
    const index = indexed();
    expect(index.size()).toBe(3);
    index.clear();
    expect(index.size()).toBe(0);
    expect(index.query('router', 10)).toEqual([]);
  });
});
