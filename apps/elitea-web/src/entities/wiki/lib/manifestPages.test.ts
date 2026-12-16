import { describe, expect, it } from 'vitest';

import { attachablePages, manifestPages } from './manifestPages';

describe('manifestPages (#3985)', () => {
  it('reads a version-2 manifest: keys only, titled by file name', () => {
    expect(
      manifestPages({ wiki_id: 'w', pages: ['w/wiki_pages/README.md', 'w/wiki_pages/arch/request-flow.md'] }),
    ).toEqual([
      { key: 'w/wiki_pages/README.md', title: 'README', failed: false, error: undefined },
      { key: 'w/wiki_pages/arch/request-flow.md', title: 'request-flow', failed: false, error: undefined },
    ]);
  });

  it('reads a version-3 manifest: the versioned key, the title, the failure and its error', () => {
    expect(
      manifestPages({
        schema_version: 3,
        wiki_id: 'w',
        pages: [
          { key: 'w/versions/v1/wiki_pages/README.md', kind: 'index', title: 'Overview', status: 'ok' },
          {
            key: 'w/versions/v1/wiki_pages/arch/flow.md',
            kind: 'page',
            title: 'Request flow',
            status: 'failed',
            error: 'timeout',
          },
          { key: 'w/versions/v1/wiki_pages/arch/untitled.md', title: '' },
        ],
      }),
    ).toEqual([
      { key: 'w/versions/v1/wiki_pages/README.md', title: 'Overview', failed: false, error: undefined },
      { key: 'w/versions/v1/wiki_pages/arch/flow.md', title: 'Request flow', failed: true, error: 'timeout' },
      { key: 'w/versions/v1/wiki_pages/arch/untitled.md', title: 'untitled', failed: false, error: undefined },
    ]);
  });

  it('drops an entry with no key instead of listing a page that cannot load', () => {
    const pages = ['', { key: '' }, 'w/wiki_pages/a.md'] as unknown as string[];
    expect(manifestPages({ wiki_id: 'w', pages }).map((page) => page.key)).toEqual(['w/wiki_pages/a.md']);
  });

  it('offers every page but a failed one as attachable context, with its title', () => {
    expect(
      attachablePages({
        wiki_id: 'w',
        pages: [
          { key: 'w/versions/v/wiki_pages/a.md', title: 'A', status: 'ok' },
          { key: 'w/versions/v/wiki_pages/b.md', title: 'B', status: 'failed', error: 'timeout' },
        ],
      }),
    ).toEqual([{ id: 'w/versions/v/wiki_pages/a.md', title: 'A' }]);
    expect(attachablePages(undefined)).toEqual([]);
  });
});
