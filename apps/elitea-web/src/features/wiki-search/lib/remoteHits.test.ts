/**
 * The server searches' text, read (issue 3994 L3/L4). The samples are the
 * engine's own formats: `search_text` (services/elitea-deepwiki-engine
 * src/ask/wiki_tools.rs) and the direct `search_symbols` answer, as both
 * fixture runners (Rust and Go) write them.
 */
import { describe, expect, it } from 'vitest';

import { parseSectionHits, parseSymbolHits } from './remoteHits';

const SECTIONS = [
  'Found 2 wiki sections for: router',
  '',
  '1. <wiki_page: acme--svc--main/versions/v2/wiki_pages/arch/router.md#flow> — Router › Flow (score 0.8123)',
  '   Each request reaches a handler.',
  '2. <wiki_page: wiki_pages/overview/getting-started.md> — Getting started (score 0.5000)',
  '',
  'Read a whole page or one section with read_wiki_page; cite a section with its marker.',
].join('\n');

describe('parseSectionHits', () => {
  it('reads each hit: its page id, slug, place and snippet', () => {
    expect(parseSectionHits(SECTIONS)).toEqual([
      { pageId: 'arch/router', slug: 'flow', place: 'Router › Flow', snippet: 'Each request reaches a handler.' },
      { pageId: 'overview/getting-started', slug: null, place: 'Getting started', snippet: '' },
    ]);
  });
  it('reads no hit out of a refusal or an empty answer', () => {
    expect(parseSectionHits('No wiki sections found for: x\nThe wiki may not be indexed yet')).toEqual([]);
    expect(parseSectionHits('')).toEqual([]);
  });
});

describe('parseSymbolHits', () => {
  it('reads a symbol with its kind, file, lines and doc', () => {
    const text = 'Found 2 symbols for: router\n\n1. `Router` (class) <code_source: internal/api/router.go:L12-L40> [2 refs] — Wires every route.\n2. `serve` (function) <code_source: cmd/main.go> [0 refs]';
    expect(parseSymbolHits(text)).toEqual([
      {
        name: 'Router',
        kind: 'class',
        marker: '<code_source: internal/api/router.go:L12-L40>',
        path: 'internal/api/router.go',
        startLine: 12,
        endLine: 40,
        doc: 'Wires every route.',
      },
      { name: 'serve', kind: 'function', marker: '<code_source: cmd/main.go>', path: 'cmd/main.go', startLine: undefined, endLine: undefined, doc: '' },
    ]);
  });
  it('reads a one-line range and skips lines that are not hits', () => {
    const [hit] = parseSymbolHits('1. `x` (const) <code_source: a.ts:L3> [1 ref]');
    expect(hit).toMatchObject({ path: 'a.ts', startLine: 3, endLine: 3 });
    expect(parseSymbolHits('No symbols found for: x')).toEqual([]);
  });
});
