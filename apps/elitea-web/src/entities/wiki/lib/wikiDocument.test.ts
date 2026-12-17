/**
 * The wiki document model (issue 3983): every citation form the engine's page
 * prompt asks for, headings that exist only inside code, `# From:` code
 * headers, duplicate and non-Latin headings.
 */
import { describe, expect, it } from 'vitest';

import { slugify } from './headingSlug';
import { cleanHeading, lineRange, parseCitations } from './wikiCitations';
import { parseWikiDocument } from './wikiDocument';

const PAGE = [
  '# Registry service',
  '',
  'The `Registry` (L24-L81) in `<code_source: src/registry.py>` keeps every entry.',
  'See <code_source: src/store.py:L10-L20> and <document_source: docs/design.md:L12-L40>.',
  '',
  '## `Registry` (L24-L81)',
  '',
  '```python',
  '# From: <code_source: src/registry.py>',
  '# Registry.add (L30-L42)',
  'def add(self, item):',
  '    # Not a heading',
  '    pass',
  '```',
  '',
  '```bash',
  '# Install',
  'pip install registry',
  '```',
  '',
  '## Usage',
  '',
  'Plain text, and a bare <code_source: README.md>.',
  '',
  '```mermaid',
  'graph TD',
  '  A --> B',
  '```',
  '',
  '## Usage',
  '',
  '### Использование',
].join('\n');

describe('parseCitations', () => {
  it('reads every marker form, mixed in one paragraph, with its range', () => {
    const text =
      '`Store.get()` (L200-L250) in `<code_source: ./src/store.py>`, then <code_source: src/a.ts:L5-L9>, ' +
      '`<code_source: src/b.ts>` and <document_source: docs/x.md:L12-L40>.';
    expect(parseCitations(text)).toEqual([
      { kind: 'file', source: 'code', path: 'src/store.py', symbol: 'Store.get()', startLine: 200, endLine: 250 },
      { kind: 'file', source: 'code', path: 'src/a.ts', startLine: 5, endLine: 9 },
      { kind: 'file', source: 'code', path: 'src/b.ts' },
      { kind: 'file', source: 'document', path: 'docs/x.md', startLine: 12, endLine: 40 },
    ]);
  });

  it('reads a single line and the GitLab-style end without an L', () => {
    expect(parseCitations('<code_source: a.go:L7> and <code_source: b.go:L3-9>')).toEqual([
      { kind: 'file', source: 'code', path: 'a.go', startLine: 7, endLine: 7 },
      { kind: 'file', source: 'code', path: 'b.go', startLine: 3, endLine: 9 },
    ]);
  });

  it('reads a wiki page marker with and without a heading', () => {
    expect(parseCitations('<wiki_page: architecture/router#notes> or <wiki_page: overview>')).toEqual([
      { kind: 'wiki_page', page: 'architecture/router', slug: 'notes' },
      { kind: 'wiki_page', page: 'overview' },
    ]);
  });

  it('leaves a symbol with lines but no file alone in body text', () => {
    expect(parseCitations('the `x` (L3) helper')).toEqual([]);
  });
});

describe('cleanHeading', () => {
  it('strips the range and backticks and keeps them as a citation', () => {
    expect(cleanHeading('`Registry` (L24-L81)')).toEqual({
      label: 'Registry',
      citations: [{ kind: 'file', source: 'code', path: '', symbol: 'Registry', startLine: 24, endLine: 81 }],
    });
  });

  it('keeps the symbol of a full marker and drops the file from the label', () => {
    expect(cleanHeading('The `Router` (L1-L9) in `<code_source: src/router.go>`')).toEqual({
      label: 'The Router',
      citations: [{ kind: 'file', source: 'code', path: 'src/router.go', symbol: 'Router', startLine: 1, endLine: 9 }],
    });
  });

  it('keeps a heading that ends in "in" or "from" when nothing was cut', () => {
    expect(cleanHeading('How to log in').label).toBe('How to log in');
    expect(cleanHeading('Data you import from').label).toBe('Data you import from');
    // …and still drops the "in" a removed marker leaves behind.
    expect(cleanHeading('Routing in <code_source: src/router.go>').label).toBe('Routing');
  });

  it('drops a bare marker and a bare range', () => {
    expect(cleanHeading('Store layer (L5-L6) <code_source: src/store.py>').label).toBe('Store layer');
  });
});

describe('parseWikiDocument', () => {
  const doc = parseWikiDocument(PAGE);

  it('lists headings outside code only, with clean labels', () => {
    expect(doc.headings.map((h) => [h.depth, h.label])).toEqual([
      [1, 'Registry service'],
      [2, 'Registry'],
      [2, 'Usage'],
      [2, 'Usage'],
      [3, 'Использование'],
    ]);
  });

  it('gives duplicate headings unique slugs, the same on every parse', () => {
    const slugs = doc.headings.map((h) => h.slug);
    expect(slugs).toEqual(['registry-service', 'registry', 'usage', 'usage-2', 'использование']);
    expect(parseWikiDocument(PAGE).headings.map((h) => h.slug)).toEqual(slugs);
  });

  it('attaches the citation a heading carried', () => {
    expect(doc.headings[1]?.citations).toEqual([
      { kind: 'file', source: 'code', path: '', symbol: 'Registry', startLine: 24, endLine: 81 },
    ]);
  });

  it('lifts the From header off a code block into its citation', () => {
    const code = doc.blocks.find((block) => block.kind === 'code' && block.lang === 'python');
    expect(code).toEqual({
      kind: 'code',
      lang: 'python',
      code: 'def add(self, item):\n    # Not a heading\n    pass',
      citation: {
        kind: 'file',
        source: 'code',
        path: 'src/registry.py',
        symbol: 'Registry.add',
        startLine: 30,
        endLine: 42,
      },
    });
  });

  it('keeps blocks in order: the title alone, then text, code, mermaid', () => {
    expect(doc.blocks.map((block) => block.kind)).toEqual(['text', 'text', 'code', 'code', 'text', 'mermaid', 'text']);
  });

  it('gives each text block the slugs of its own headings (issue 3986)', () => {
    const slugs = doc.blocks.flatMap((block) => (block.kind === 'text' ? [block.slugs] : []));
    expect(slugs).toEqual([['registry-service'], ['registry'], ['usage'], ['usage-2', 'использование']]);
  });

  it('cuts text blocks at every marker, keeping the cited symbol', () => {
    const body = doc.blocks[1];
    if (body?.kind !== 'text') throw new Error('expected text');
    expect(body.parts.filter((part) => part.kind === 'citation')).toEqual([
      {
        kind: 'citation',
        keep: 'Registry',
        citation: {
          kind: 'file',
          source: 'code',
          path: 'src/registry.py',
          symbol: 'Registry',
          startLine: 24,
          endLine: 81,
        },
      },
      { kind: 'citation', keep: '', citation: { kind: 'file', source: 'code', path: 'src/store.py', startLine: 10, endLine: 20 } },
      {
        kind: 'citation',
        keep: '',
        citation: { kind: 'file', source: 'document', path: 'docs/design.md', startLine: 12, endLine: 40 },
      },
      // The heading's own range: a chip in the body heading, not text.
      {
        kind: 'citation',
        keep: 'Registry',
        citation: { kind: 'file', source: 'code', path: '', symbol: 'Registry', startLine: 24, endLine: 81 },
      },
    ]);
    // Nothing of a marker is left in the text parts.
    const text = body.parts.flatMap((part) => (part.kind === 'text' ? [part.text] : [])).join('');
    expect(text).not.toMatch(/code_source|document_source|\(L\d/);
    expect(text).toContain('## ');
  });

  it('keeps a block without markers as one text part', () => {
    const plain = parseWikiDocument('Just text, `code` and (parenthesis).');
    const block = plain.blocks[0];
    expect(block?.kind === 'text' ? block.parts : null).toEqual([
      { kind: 'text', text: 'Just text, `code` and (parenthesis).' },
    ]);
  });

  it('collects every citation and the distinct files the page cites', () => {
    expect(doc.citations).toHaveLength(6);
    expect(doc.pageSources).toEqual([
      { source: 'code', path: 'src/registry.py' },
      { source: 'code', path: 'src/store.py' },
      { source: 'document', path: 'docs/design.md' },
      { source: 'code', path: 'README.md' },
    ]);
  });

  it('splits the text into heading-delimited sections', () => {
    expect(doc.sections.map((s) => s.slug)).toEqual([
      'registry-service',
      'registry',
      'usage',
      'usage-2',
      'использование',
    ]);
    expect(doc.sections[2]?.text).toContain('Plain text');
    expect(doc.sections[1]?.text).toContain('pip install registry');
  });

  it('gives a page with no headings one intro section', () => {
    const plain = parseWikiDocument('Just text.');
    expect(plain.headings).toEqual([]);
    expect(plain.sections).toEqual([{ slug: null, label: null, text: 'Just text.' }]);
  });
});

describe('slugify', () => {
  it('keeps letters of any script and falls back for symbols only', () => {
    expect(slugify('API: Überblick & Setup')).toBe('api-überblick-setup');
    expect(slugify('日本語 見出し')).toBe('日本語-見出し');
    expect(slugify('***')).toBe('section');
  });
});

describe('edges of the model', () => {
  it('keeps a start line alone, and drops an end before the start', () => {
    expect(lineRange('12', undefined)).toEqual({ startLine: 12, endLine: 12 });
    expect(lineRange('20', '10')).toEqual({ startLine: 20, endLine: 20 });
    expect(lineRange(undefined, '10')).toEqual({});
  });

  it('lifts a From header with no symbol line, and leaves code without one alone', () => {
    const doc = parseWikiDocument(
      ['```go', '// From: <code_source: src/a.go>', 'package a', '```', '', '```', 'plain', '```'].join('\n'),
    );
    const code = doc.blocks.flatMap((block) => (block.kind === 'code' ? [block] : []));
    expect(code.map((block) => block.code)).toEqual(['package a', 'plain']);
    expect(code[0]?.citation).toMatchObject({ kind: 'file', path: 'src/a.go' });
    expect(code[1]?.citation).toBeUndefined();
    expect(doc.pageSources).toEqual([{ source: 'code', path: 'src/a.go' }]);
  });

  it('reads a document source and a wiki page marker without a heading', () => {
    expect(parseCitations('See <document_source: docs/x.md> and <wiki_page: Setup Guide>.')).toEqual([
      expect.objectContaining({ kind: 'file', source: 'document', path: 'docs/x.md' }),
      { kind: 'wiki_page', page: 'Setup Guide' },
    ]);
  });
});
