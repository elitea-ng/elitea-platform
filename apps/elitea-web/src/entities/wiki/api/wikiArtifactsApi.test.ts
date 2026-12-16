import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { listWikiObjects } from './wikiArtifactsApi';

const BASE = 'http://elitea.test/api/v2';
const LIST_ROUTE = `${BASE}/artifacts/objects/:projectId/:bucket`;

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
});
afterEach(() => {
  resetGeneratedClient();
});

const object = (key: string) => ({ key, size_bytes: 1 });

describe('listWikiObjects', () => {
  it('follows the cursor to the end of the listing (issue 3985: five versions per wiki pass one page)', async () => {
    const cursors: (string | null)[] = [];
    server.use(
      http.get(LIST_ROUTE, ({ request }) => {
        const cursor = new URL(request.url).searchParams.get('cursor');
        cursors.push(cursor);
        if (cursor === null) {
          return HttpResponse.json({ objects: [object('a/wiki_manifest_1.json')], common_prefixes: [], next_cursor: 'c2' });
        }
        return HttpResponse.json({ objects: [object('z/wiki_manifest_1.json')], common_prefixes: [] });
      }),
    );
    const keys = (await listWikiObjects('7')).map((o) => o.key);
    expect(keys).toEqual(['a/wiki_manifest_1.json', 'z/wiki_manifest_1.json']);
    expect(cursors).toEqual([null, 'c2']);
  });

  it('refuses a listing whose cursor never ends rather than looping forever', async () => {
    server.use(
      http.get(LIST_ROUTE, () => HttpResponse.json({ objects: [], common_prefixes: [], next_cursor: 'again' })),
    );
    await expect(listWikiObjects('7')).rejects.toThrow(/did not end/);
  });
});
