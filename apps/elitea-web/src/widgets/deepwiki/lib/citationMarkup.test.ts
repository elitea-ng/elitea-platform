/**
 * Citation chips (issue 3986): every marker form the engine writes becomes a
 * chip, each chip opens the cited lines at the wiki's commit on the four code
 * hosts, and a chip that cannot link is plain — never a wrong link.
 */
import { describe, expect, it } from 'vitest';

import { parseWikiDocument } from '@/entities/wiki';

import { citationHref, citationHtml, citationLabel, partsToMarkdown, rangeLabel, wikiPageOfHref } from './citationMarkup';

const SHA = '1a2b3c4d5e6f7a8b9c0d1e2f3a4b5c6d7e8f9a0b';
const GITHUB = { repository: 'acme/svc', provider_type: 'github', commit_hash: SHA };

/** The first text block of `markdown`, with its markers as chips. */
function render(markdown: string, wiki = GITHUB): string {
  const block = parseWikiDocument(markdown).blocks.find((candidate) => candidate.kind === 'text');
  if (block?.kind !== 'text') throw new Error('no text block');
  return partsToMarkdown(block.parts, wiki);
}

describe('every citation form renders as a chip', () => {
  it('form 1: the symbol stays as code, its file and lines become a chip', () => {
    const out = render('The `Registry` (L45-L120) in `<code_source: src/registry.py>` keeps entries.');
    expect(out).toBe(
      'The `Registry` ' +
        `<a href="https://github.com/acme/svc/blob/${SHA}/src/registry.py#L45-L120" target="_blank" rel="noopener noreferrer" ` +
        'title="Open src/registry.py · L45–120 on the code host"><cite>src/registry.py · L45–120 ↗</cite></a> keeps entries.',
    );
  });

  it('form 2: a ranged and a bare code source', () => {
    const out = render('See <code_source: src/a.ts:L5-L9> and `<code_source: src/b.ts>`.');
    expect(out).toContain(`href="https://github.com/acme/svc/blob/${SHA}/src/a.ts#L5-L9"`);
    expect(out).toContain('<cite>src/a.ts · L5–9 ↗</cite>');
    expect(out).toContain(`href="https://github.com/acme/svc/blob/${SHA}/src/b.ts"`);
    expect(out).toContain('<cite>src/b.ts ↗</cite>');
  });

  it('form 4: a document source is a chip that opens the document', () => {
    const out = render('Read <document_source: docs/x.md:L12-L40>.');
    expect(out).toContain(`href="https://github.com/acme/svc/blob/${SHA}/docs/x.md#L12-L40"`);
    expect(out).toContain('<cite>docs/x.md · L12–40 ↗</cite>');
  });

  it('a heading range is a chip in the heading, not text', () => {
    const out = render('## `Registry` (L24-L81)');
    expect(out).toBe('## `Registry` <cite title="L24–81">L24–81</cite>');
  });

  it('a wiki page marker links to the page on this route', () => {
    const out = render('Next: <wiki_page: architecture/router#setup>.');
    expect(out).toContain('<a href="?page=architecture%2Frouter#setup"><cite>architecture/router</cite></a>');
    expect(wikiPageOfHref('?page=architecture%2Frouter#setup')).toEqual({ page: 'architecture/router', slug: 'setup' });
    expect(wikiPageOfHref('?page=a')).toEqual({ page: 'a', slug: null });
    expect(wikiPageOfHref('https://github.com/x')).toBeNull();
    expect(wikiPageOfHref('?page=')).toBeNull();
  });

  it('leaves no raw marker behind', () => {
    const out = render(
      'A `X` (L1-L2) in `<code_source: a.py>`, <code_source: b.py:L3>, <document_source: c.md> and <wiki_page: D>.',
    );
    expect(out).not.toMatch(/<code_source|<document_source|<wiki_page/);
    expect(out.match(/<cite/g)).toHaveLength(4);
  });
});

describe('chip links', () => {
  const file = { kind: 'file', source: 'code', path: 'src/a.cs', startLine: 45, endLine: 120 } as const;

  it('opens the exact lines at the commit on GitHub, GitLab, Bitbucket and Azure DevOps', () => {
    expect(citationHref(file, GITHUB)).toBe(`https://github.com/acme/svc/blob/${SHA}/src/a.cs#L45-L120`);
    expect(citationHref(file, { ...GITHUB, provider_type: 'gitlab' })).toBe(
      `https://gitlab.com/acme/svc/-/blob/${SHA}/src/a.cs#L45-120`,
    );
    expect(citationHref(file, { ...GITHUB, provider_type: 'bitbucket' })).toBe(
      `https://bitbucket.org/acme/svc/src/${SHA}/src/a.cs#lines-45:120`,
    );
    expect(citationHref(file, { repository: 'org/proj/repo', provider_type: 'ado_repos', commit_hash: SHA })).toBe(
      `https://dev.azure.com/org/proj/_git/repo?path=/src/a.cs&version=GC${SHA}` +
        '&line=45&lineEnd=120&lineStartColumn=1&lineEndColumn=1',
    );
  });

  it('is plain, not a link, without a commit, a provider or a path', () => {
    expect(citationHref(file, { ...GITHUB, commit_hash: null })).toBeNull();
    expect(citationHref(file, { ...GITHUB, provider_type: 'artifact' })).toBeNull();
    expect(citationHref({ ...file, path: '' }, GITHUB)).toBeNull();
    expect(citationHtml(file, { ...GITHUB, commit_hash: null })).toBe(
      '<cite title="src/a.cs · L45–120">src/a.cs · L45–120</cite>',
    );
  });

  it('escapes what it writes: a path cannot become markup or markdown', () => {
    const html = citationHtml({ kind: 'file', source: 'code', path: 'a/<b>_*x*_.ts' }, { ...GITHUB, commit_hash: null });
    expect(html).not.toContain('<b>');
    expect(html).toContain('a/&lt;b&gt;&#x5F;&#x2A;x&#x2A;&#x5F;.ts');
  });
});

describe('labels', () => {
  it('reads a range, a single line and none', () => {
    expect(rangeLabel(45, 120)).toBe('L45–120');
    expect(rangeLabel(7, 7)).toBe('L7');
    expect(rangeLabel(undefined, undefined)).toBe('');
    expect(citationLabel({ kind: 'wiki_page', page: 'Setup' })).toBe('Setup');
    expect(citationLabel({ kind: 'file', source: 'code', path: 'a.ts' })).toBe('a.ts');
  });
});
