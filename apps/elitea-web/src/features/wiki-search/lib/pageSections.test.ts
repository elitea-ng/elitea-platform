/** A page cut into searchable sections (issue 3988), with the document model's slugs and the heading path. */
import { describe, expect, it } from 'vitest';

import { pageSections, type SearchPage } from './pageSections';
import { plainText, tokenize } from './searchText';

const PAGE: SearchPage = { id: 'arch/router', key: 'wiki_pages/arch/router.md', title: 'Router', sectionTitle: 'Architecture', failed: false };

const MARKDOWN = [
  '# Router',
  '',
  'The router is the entry point. <code_source: internal/api/router.go:L12-L40>',
  '',
  '## Request handling',
  '',
  'Each **request** goes through [middleware](https://example.test).',
  '',
  '### Middleware',
  '',
  '```go',
  '# Not a heading',
  'func Use() {}',
  '```',
  '',
  '## Storage',
  '',
  'Nothing is stored.',
].join('\n');

describe('pageSections', () => {
  it('splits a page at its headings, with slugs and the Section › H2 › H3 path', () => {
    const sections = pageSections(PAGE, MARKDOWN);
    expect(sections.map((section) => [section.slug, section.path])).toEqual([
      ['router', ['Architecture']],
      ['request-handling', ['Architecture', 'Request handling']],
      ['middleware', ['Architecture', 'Request handling', 'Middleware']],
      ['storage', ['Architecture', 'Storage']],
    ]);
  });

  it('keeps prose and code, drops citation markers and link targets', () => {
    const [intro, handling, middleware] = pageSections(PAGE, MARKDOWN);
    expect(intro?.text).toBe('The router is the entry point.');
    expect(handling?.text).toBe('Each request goes through middleware.');
    // A fenced `#` line is code, not a heading: it stays text of its section.
    expect(middleware?.text).toContain('Not a heading');
  });

  it('carries the page and needs no section title', () => {
    const sections = pageSections({ ...PAGE, sectionTitle: '' }, '## Only\n\nText.');
    expect(sections).toEqual([
      { pageId: 'arch/router', pageTitle: 'Router', path: ['Only'], slug: 'only', heading: 'Only', text: 'Text.' },
    ]);
  });
});

describe('searchText', () => {
  it('tokenises folded words in any script', () => {
    expect(tokenize('Déploiement, RÉSUMÉ & 日本語 v2')).toEqual(['deploiement', 'resume', '日本語', 'v2']);
  });

  it('removes markup a reader never sees', () => {
    expect(plainText('> **Bold** `code` <wiki_page: a/b> ![img](x.png) | cell |')).toBe('Bold code img cell');
    // Code keeps its text; only citation markers go, there too.
    expect(plainText('Holds a `Vec<RouterConfig>` and <span>html</span>.')).toBe('Holds a Vec<RouterConfig> and html .');
    expect(plainText('```rust\n// From: <code_source: src/lib.rs>\nif a < b && c > d {}\nlet m: Map<String, Router>;\n```')).toBe(
      '// From: if a < b && c > d {} let m: Map<String, Router>;',
    );
  });
});
