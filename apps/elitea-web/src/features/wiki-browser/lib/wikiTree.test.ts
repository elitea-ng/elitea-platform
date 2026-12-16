/**
 * The page tree (issue 3984): built from the folder layout alone, from the
 * engine's structure file, and from a manifest v3 entry; the README pinned
 * first; a failed page marked.
 */
import { describe, expect, it } from 'vitest';

import { buildWikiTree, titleFromSlug } from './wikiTree';
import { engineSlug, readStructure, structureKeyFor } from './wikiStructure';

const WIKI = 'acme--svc--main';
const PAGES = [
  `${WIKI}/wiki_pages/README.md`,
  `${WIKI}/wiki_pages/getting-started/install.md`,
  `${WIKI}/wiki_pages/architecture-data-flow/request-flow.md`,
  `${WIKI}/wiki_pages/architecture-data-flow/router.md`,
  `${WIKI}/wiki_pages/getting-started/configure.md`,
];

const STRUCTURE = {
  wiki_title: 'Service',
  sections: [
    {
      section_name: 'Architecture & Data Flow',
      pages: [
        { page_name: 'router.md', page_content: '# The `Router` (L1-L40)\n\nText.' },
        { page_name: 'request-flow.md', page_content: '```bash\n# not a title\n```\n\n# Request lifecycle' },
      ],
    },
    {
      section_name: 'Getting started',
      pages: [
        { page_name: 'install.md', page_content: '# Installing' },
        { page_name: 'configure.md', page_content: '' },
      ],
    },
  ],
};

describe('buildWikiTree from the folder layout', () => {
  const tree = buildWikiTree({ wikiId: WIKI, pages: PAGES });

  it('pins the README first as the overview', () => {
    expect(tree.overview).toMatchObject({ id: 'README', overview: true });
    expect(tree.order[0]?.id).toBe('README');
  });

  it('groups pages by section folder in manifest order, with title-cased slugs', () => {
    expect(tree.sections.map((s) => [s.id, s.title, s.pages.map((p) => p.title)])).toEqual([
      ['getting-started', 'Getting Started', ['Install', 'Configure']],
      ['architecture-data-flow', 'Architecture Data Flow', ['Request Flow', 'Router']],
    ]);
  });

  it('keeps the manifest key for fetching and uses the path under wiki_pages as the id', () => {
    expect(tree.sections[1]?.pages[1]).toMatchObject({
      id: 'architecture-data-flow/router',
      key: `${WIKI}/wiki_pages/architecture-data-flow/router.md`,
      sectionId: 'architecture-data-flow',
    });
  });

  it('reads relative keys the fixture runner writes the same way', () => {
    const relative = buildWikiTree({ wikiId: WIKI, pages: ['wiki_pages/architecture/router.md'] });
    expect(relative.order.map((p) => p.id)).toEqual(['architecture/router']);
  });

  it('marks a page whose object is empty as failed', () => {
    const sizes = new Map([[`${WIKI}/wiki_pages/getting-started/install.md`, 0]]);
    const marked = buildWikiTree({ wikiId: WIKI, pages: PAGES, sizes });
    expect(marked.order.filter((p) => p.failed).map((p) => p.id)).toEqual(['getting-started/install']);
  });
});

describe('buildWikiTree with the structure file', () => {
  const tree = buildWikiTree({ wikiId: WIKI, pages: PAGES, structure: readStructure(STRUCTURE) });

  it('takes section names, page titles and order from it', () => {
    expect(tree.sections.map((s) => [s.title, s.pages.map((p) => p.title)])).toEqual([
      ['Architecture & Data Flow', ['The Router', 'Request lifecycle']],
      ['Getting started', ['Installing', 'Configure']],
    ]);
  });

  it('walks Overview, then each section, in reading order', () => {
    expect(tree.order.map((p) => p.id)).toEqual([
      'README',
      'architecture-data-flow/router',
      'architecture-data-flow/request-flow',
      'getting-started/install',
      'getting-started/configure',
    ]);
  });
});

describe('buildWikiTree ranking', () => {
  it('puts a page the structure file does not know after the pages it places', () => {
    const structure = readStructure({
      sections: [{ section_name: 'S', pages: [{ page_name: 'b.md' }, { page_name: 'c.md' }, { page_name: 'd.md' }] }],
    });
    // `a.md` is first in the manifest but unknown to the structure file: on
    // one scale with the structure's order it would have ranked 0 and led.
    const tree = buildWikiTree({
      wikiId: 'w',
      pages: ['w/wiki_pages/s/a.md', 'w/wiki_pages/s/d.md', 'w/wiki_pages/s/c.md', 'w/wiki_pages/s/b.md'],
      structure,
    });
    expect(tree.order.map((p) => p.id)).toEqual(['s/b', 's/c', 's/d', 's/a']);
  });

  it('reads a title past a tilde fence, and only the first heading', () => {
    const structure = readStructure({
      sections: [
        {
          section_name: 'S',
          pages: [{ page_name: 'x.md', page_content: '~~~\n# no\n~~~\n## Real `X` (L1-L2)\n# Later' }],
        },
      ],
    });
    expect(structure.pages.get('s/x.md')?.title).toBe('Real X');
  });
});

describe('buildWikiTree with manifest v3 entries', () => {
  it('reads title, section title, order and status from the entry', () => {
    const tree = buildWikiTree({
      wikiId: WIKI,
      pages: [
        { key: `${WIKI}/versions/v2/wiki_pages/ops/run.md`, title: 'Running it', section_title: 'Ops', order: 2 },
        {
          key: `${WIKI}/versions/v2/wiki_pages/ops/deploy.md`,
          title: 'Deploying',
          section_title: 'Ops',
          order: 1,
          status: 'failed',
        },
        { not: 'a page' },
      ],
    });
    expect(tree.order.map((p) => [p.id, p.title, p.failed])).toEqual([
      ['ops/deploy', 'Deploying', true],
      ['ops/run', 'Running it', false],
    ]);
    expect(tree.sections[0]?.title).toBe('Ops');
  });
});

describe('structure helpers', () => {
  it('slugs a section name as the engine names its folder', () => {
    expect(engineSlug('Architecture & Data Flow — Ünï_x')).toBe('architecture-data-flow-ünï_x');
    expect(engineSlug('!!!')).toBe('section');
  });

  it('picks the structure file written by the same run as the manifest', () => {
    const keys = [
      `${WIKI}/analysis/wiki_structure_20261201_100000.json`,
      `${WIKI}/analysis/wiki_structure_20261210_120000.json`,
      `other/analysis/wiki_structure_20261211_000000.json`,
    ];
    expect(structureKeyFor(keys, WIKI, '2026-12-01T10:02:00+00:00')).toBe(keys[0]);
    expect(structureKeyFor(keys, WIKI, '2026-12-10T12:01:00+00:00')).toBe(keys[1]);
    expect(structureKeyFor(keys, WIKI, undefined)).toBe(keys[1]);
    expect(structureKeyFor(keys, 'none', undefined)).toBeNull();
  });

  it('title-cases a slug', () => {
    expect(titleFromSlug('request-flow.md')).toBe('Request Flow');
  });
});
