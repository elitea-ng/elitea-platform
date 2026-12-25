/**
 * `useWikiTree` (issue 3984): the structure file written by the same run is
 * fetched for titles; without one the tree reads the file names; an empty
 * object marks its page failed.
 */
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderHook, waitFor } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import type { WikiManifest } from '@/entities/wiki';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { useWikiTree } from './useWikiTree';

const BASE = 'http://elitea.test/api/v2';
const WIKI: WikiManifest = {
  wiki_id: 'w',
  created_at: '2026-12-16T14:00:30+00:00',
  pages: ['w/wiki_pages/setup/a.md', 'w/wiki_pages/setup/b.md'],
};
const STRUCTURE_KEY = 'w/analysis/wiki_structure_20261216_140000.json';

function wrapper({ children }: { readonly children: React.ReactNode }) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  return <QueryClientProvider client={client}>{children}</QueryClientProvider>;
}

let structureReads = 0;

beforeEach(() => {
  structureReads = 0;
  configureGeneratedClient({ baseUrl: BASE });
  server.use(
    http.get(`${BASE}/artifacts/objects/:projectId/:bucket/*`, ({ params }) => {
      if (String(params['0']) !== STRUCTURE_KEY) return HttpResponse.json({ error: 'missing' }, { status: 404 });
      structureReads += 1;
      return HttpResponse.json({
        sections: [{ section_name: 'Setup', pages: [{ page_name: 'a.md', page_content: '# Installing it' }] }],
      });
    }),
  );
});
afterEach(() => {
  resetGeneratedClient();
});

describe('useWikiTree', () => {
  it('reads titles from the structure file the run wrote, and marks an empty page failed', async () => {
    const objects = [
      { key: STRUCTURE_KEY, size_bytes: 10 },
      { key: 'w/wiki_pages/setup/a.md', size_bytes: 10 },
      { key: 'w/wiki_pages/setup/b.md', size_bytes: 0 },
    ];
    const { result } = renderHook(() => useWikiTree('00000007-0000-4000-8001-000000000000', WIKI, objects), { wrapper });
    // Before the file answers, the file names stand in.
    expect(result.current.order.map((page) => page.title)).toEqual(['A', 'B']);
    await waitFor(() => {
      expect(result.current.order[0]?.title).toBe('Installing it');
    });
    expect(result.current.order.map((page) => [page.title, page.failed])).toEqual([
      ['Installing it', false],
      ['B', true],
    ]);
    expect(structureReads).toBe(1);
  });

  it('builds from the file names, and reads nothing, when the run wrote no structure file', () => {
    const { result } = renderHook(() => useWikiTree('7', WIKI, []), { wrapper });
    expect(result.current.sections.map((section) => section.title)).toEqual(['Setup']);
    expect(structureReads).toBe(0);
  });

  it('is empty without a wiki', () => {
    const { result } = renderHook(() => useWikiTree('7', undefined, []), { wrapper });
    expect(result.current).toEqual({ overview: null, sections: [], order: [] });
  });
});
