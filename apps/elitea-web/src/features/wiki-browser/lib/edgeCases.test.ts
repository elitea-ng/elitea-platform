/**
 * The edges of the wiki-browser helpers (issue 3984): loose pages, links
 * without a page or a heading, typing targets, manifests without a time or a
 * commit, keys outside `wiki_pages/`, and malformed structure files.
 */
import { describe, expect, it } from 'vitest';

import { visibleRows } from './treeRows';
import { isTypingTarget } from './typingTarget';
import { wikiLinkUrl } from './wikiLink';
import { readStructure } from './wikiStructure';
import { buildWikiTree } from './wikiTree';
import { openVersion, shortSha, versionId, versionOptions } from './wikiVersions';

describe('visibleRows', () => {
  it('lists a page outside any section without a section row', () => {
    const tree = buildWikiTree({ wikiId: 'w', pages: ['w/wiki_pages/loose.md', 'w/wiki_pages/s/a.md'] });
    const rows = visibleRows(tree, new Set());
    expect(rows.map((row) => (row.kind === 'section' ? `[${row.section.id}]` : row.page.id))).toEqual([
      'loose',
      '[s]',
      's/a',
    ]);
    expect(rows[0]).toMatchObject({ nested: false });
  });
});

describe('wikiLinkUrl', () => {
  it('drops the page and the hash when the link has neither', () => {
    expect(wikiLinkUrl('https://host/app/deepwiki?page=a&x=1#h', { page: null, slug: null })).toBe(
      'https://host/app/deepwiki?x=1',
    );
  });
});

describe('isTypingTarget', () => {
  it('is true for fields and false for everything else', () => {
    expect(isTypingTarget(document.createElement('input'))).toBe(true);
    expect(isTypingTarget(document.createElement('textarea'))).toBe(true);
    expect(isTypingTarget(document.createElement('select'))).toBe(true);
    expect(isTypingTarget(document.createElement('div'))).toBe(false);
    expect(isTypingTarget(null)).toBe(false);
    expect(isTypingTarget(window)).toBe(false);
  });

  it('is true for editable content', () => {
    const editor = document.createElement('div');
    Object.defineProperty(editor, 'isContentEditable', { value: true });
    expect(isTypingTarget(editor)).toBe(true);
  });
});

describe('versions without a time or a commit', () => {
  it('labels by time alone without a commit, by title alone without either', () => {
    const labels = versionOptions(
      [
        { wiki_id: 'w', wiki_version_id: 'v1', created_at: '2026-12-16T14:02:00+00:00' },
        { wiki_id: 'w' },
        { wiki_id: 'w', wiki_version_id: 'v3', created_at: 'not a date', commit_hash: 'abcdef0123' },
      ],
      { locale: 'en-US', timeZone: 'UTC' },
    ).map((option) => [option.id, option.label]);
    expect(labels).toEqual([
      ['v1', 'Dec 16, 14:02'],
      ['w', 'w'],
      ['v3', 'w · abcdef01'],
    ]);
  });

  it('reads ids and short shas that are missing', () => {
    expect(versionId({})).toBe('');
    expect(shortSha({})).toBe('');
    expect(openVersion(undefined, 'v1')).toBeUndefined();
    expect(openVersion([], null)).toBeUndefined();
  });
});

describe('page keys outside wiki_pages/', () => {
  it('reads the path under the wiki id, or the key as it is', () => {
    const tree = buildWikiTree({ wikiId: 'w', pages: ['w/notes/a.md', 'other/b.md', 42, ''] });
    expect(tree.order.map((page) => page.id)).toEqual(['notes/a', 'other/b']);
  });
});

describe('readStructure on malformed input', () => {
  it('skips what it cannot read and never throws', () => {
    const structure = readStructure({
      sections: [
        null,
        'text',
        { section_name: '', pages: [{ page_name: 'x.md', page_content: '# X' }] },
        { section_name: 'Named', pages: 'not a list' },
        { section_name: 'Named', pages: [{ page_name: '' }, null, { page_name: 'y.md', page_content: 42 }] },
      ],
    });
    expect([...structure.sections]).toEqual([['named', 'Named']]);
    expect([...structure.pages.keys()]).toEqual(['section/x.md', 'named/y.md']);
    expect(structure.pages.get('named/y.md')?.title).toBe('');
    expect(readStructure(null).pages.size).toBe(0);
    expect(readStructure({ sections: 'no' }).sections.size).toBe(0);
  });

  it('skips headings inside a fence until the SAME fence closes it', () => {
    const structure = readStructure({
      sections: [
        {
          section_name: 'S',
          pages: [{ page_name: 'a.md', page_content: '````\n```\n# inside\n````\n# Outside' }],
        },
      ],
    });
    expect(structure.pages.get('s/a.md')?.title).toBe('Outside');
  });
});
