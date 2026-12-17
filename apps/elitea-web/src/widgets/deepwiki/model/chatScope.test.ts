/** The chat scope (issue 3990): its label and what it adds to a question. */
import { describe, expect, it } from 'vitest';

import { explainQuestion, scopeLabel, scopeTitle, scopedAttachments, WHOLE_WIKI, type WikiChatScope } from './chatScope';

const PAGE: WikiChatScope = { kind: 'page', pageKey: 'wiki_pages/a.md', page: 'A' };
const SECTION: WikiChatScope = { kind: 'section', pageKey: 'wiki_pages/a.md', page: 'A', slug: 's', section: 'S', text: 'x'.repeat(7000) };
const FILE = { name: 'notes.txt', content: 'n' };

describe('scopedAttachments', () => {
  it('adds nothing for the whole wiki', () => {
    expect(scopedAttachments(WHOLE_WIKI, ['wiki_pages/b.md'], [FILE])).toEqual({ contextPaths: ['wiki_pages/b.md'], attachments: [FILE] });
  });

  it('puts the page first, once, beside pages attached by hand', () => {
    expect(scopedAttachments(PAGE, ['wiki_pages/b.md', 'wiki_pages/a.md'], [])).toEqual({
      contextPaths: ['wiki_pages/a.md', 'wiki_pages/b.md'],
      attachments: [],
    });
  });

  it('sends a section’s text first, within the per-file budget counted in code points', () => {
    const out = scopedAttachments(SECTION, [], [FILE]);
    expect(out.contextPaths).toEqual(['wiki_pages/a.md']);
    expect(out.attachments).toEqual([{ name: 'A › S', content: 'x'.repeat(6000) }, FILE]);
    const emoji: WikiChatScope = { kind: 'section', pageKey: 'wiki_pages/a.md', page: 'A', slug: 's', section: 'S', text: '😀'.repeat(6001) };
    expect(Array.from(scopedAttachments(emoji, [], []).attachments[0]?.content ?? '')).toHaveLength(6000);
  });

  it('never drops a file the reader attached: with every slot taken, the section text stays out', () => {
    const files = Array.from({ length: 5 }, (_, index) => ({ name: `f${String(index)}`, content: '' }));
    const out = scopedAttachments(SECTION, [], files);
    expect(out.contextPaths).toEqual(['wiki_pages/a.md']);
    expect(out.attachments).toEqual(files);
  });
});

describe('labels', () => {
  it('names each scope', () => {
    expect(scopeLabel(WHOLE_WIKI)).toBe('Whole wiki');
    expect(scopeLabel(PAGE)).toBe('This page');
    expect(scopeLabel(SECTION)).toBe('This page › S');
    expect(scopeTitle(PAGE)).toBe('A');
    expect(scopeTitle(SECTION)).toBe('A › S');
    expect(scopeTitle(WHOLE_WIKI)).toMatch(/every page/);
    expect(explainQuestion('Routing')).toBe('Explain Routing');
  });
});
