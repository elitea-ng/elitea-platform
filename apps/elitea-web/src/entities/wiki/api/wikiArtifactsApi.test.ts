/**
 * The wiki bucket reads and the page write, against the object routes
 * (issue 3984 added the structure file read). Each reader accepts the
 * transport's `{ data }` envelope and a raw body, and says `undefined` for a
 * shape it does not understand rather than inventing an empty one.
 */
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import {
  fetchWikiManifest,
  fetchWikiPage,
  fetchWikiStructure,
  listWikiObjects,
  manifestKeys,
  putWikiPage,
} from './wikiArtifactsApi';

const BASE = 'http://elitea.test/api/v2';
const LIST = `${BASE}/artifacts/objects/:projectId/:bucket`;
const OBJECT = `${BASE}/artifacts/objects/:projectId/:bucket/*`;

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
});
afterEach(() => {
  resetGeneratedClient();
});

describe('listWikiObjects and manifestKeys', () => {
  it('lists the bucket and picks the manifests out of it', async () => {
    let path = '';
    server.use(
      http.get(LIST, ({ request }) => {
        path = new URL(request.url).pathname;
        return HttpResponse.json({
          objects: [
            { key: 'w/wiki_manifest_v1.json', size_bytes: 1 },
            { key: 'w/wiki_pages/a.md', size_bytes: 1 },
          ],
        });
      }),
    );
    const objects = await listWikiObjects('00000007-0000-4000-8001-000000000000', 'my bucket');
    expect(path).toBe('/api/v2/artifacts/objects/00000007-0000-4000-8001-000000000000/my%20bucket');
    expect(manifestKeys(objects)).toEqual(['w/wiki_manifest_v1.json']);
  });

  it('is an empty list for a body without objects', async () => {
    server.use(http.get(LIST, () => HttpResponse.json({ something: 'else' })));
    expect(await listWikiObjects('00000007-0000-4000-8001-000000000000')).toEqual([]);
  });

  it('follows the cursor to the end of the listing (issue 3985: five versions per wiki pass one page)', async () => {
    const cursors: (string | null)[] = [];
    server.use(
      http.get(LIST, ({ request }) => {
        const cursor = new URL(request.url).searchParams.get('cursor');
        cursors.push(cursor);
        if (cursor === null) {
          return HttpResponse.json({
            objects: [{ key: 'a/wiki_manifest_1.json', size_bytes: 1 }],
            common_prefixes: [],
            next_cursor: 'c2',
          });
        }
        return HttpResponse.json({ objects: [{ key: 'z/wiki_manifest_1.json', size_bytes: 1 }], common_prefixes: [] });
      }),
    );
    const keys = (await listWikiObjects('00000007-0000-4000-8001-000000000000')).map((o) => o.key);
    expect(keys).toEqual(['a/wiki_manifest_1.json', 'z/wiki_manifest_1.json']);
    expect(cursors).toEqual([null, 'c2']);
  });

  it('refuses a listing whose cursor never ends rather than looping forever', async () => {
    server.use(http.get(LIST, () => HttpResponse.json({ objects: [], common_prefixes: [], next_cursor: 'again' })));
    await expect(listWikiObjects('00000007-0000-4000-8001-000000000000')).rejects.toThrow(/did not end/);
  });
});

describe('fetchWikiManifest', () => {
  it('reads a manifest and encodes each key segment on its own', async () => {
    let path = '';
    server.use(
      http.get(OBJECT, ({ request }) => {
        path = new URL(request.url).pathname;
        return HttpResponse.json({ wiki_id: 'w', pages: [] });
      }),
    );
    expect(await fetchWikiManifest('00000007-0000-4000-8001-000000000000', 'w x/wiki_manifest_1.json')).toEqual({ wiki_id: 'w', pages: [] });
    expect(path).toMatch(/\/w%20x\/wiki_manifest_1\.json$/);
  });

  it('is undefined for a body that is not a manifest', async () => {
    server.use(http.get(OBJECT, () => HttpResponse.json({ data: { nope: 1 } })));
    expect(await fetchWikiManifest('00000007-0000-4000-8001-000000000000', 'w/wiki_manifest_1.json')).toBeUndefined();
  });
});

describe('fetchWikiStructure', () => {
  it('reads an object with a sections array', async () => {
    const structure = { wiki_title: 'T', sections: [{ section_name: 'S', pages: [] }] };
    server.use(http.get(OBJECT, () => HttpResponse.json(structure)));
    expect(await fetchWikiStructure('00000007-0000-4000-8001-000000000000', 'w/analysis/wiki_structure_1.json')).toEqual(structure);
  });

  it('is undefined when there is no sections array', async () => {
    server.use(http.get(OBJECT, () => HttpResponse.json({ sections: 'no' })));
    expect(await fetchWikiStructure('00000007-0000-4000-8001-000000000000', 'w/analysis/wiki_structure_1.json')).toBeUndefined();
  });
});

describe('fetchWikiPage', () => {
  it('reads the page text under the wiki id', async () => {
    let path = '';
    server.use(
      http.get(OBJECT, ({ request }) => {
        path = new URL(request.url).pathname;
        return HttpResponse.text('# Page');
      }),
    );
    expect(await fetchWikiPage('00000007-0000-4000-8001-000000000000', 'w', 'wiki_pages/a.md')).toBe('# Page');
    expect(path).toMatch(/\/w\/wiki_pages\/a\.md$/);
  });

  it('is undefined when the body is not text', async () => {
    server.use(http.get(OBJECT, () => HttpResponse.json({ data: { not: 'text' } })));
    expect(await fetchWikiPage('00000007-0000-4000-8001-000000000000', 'w', 'wiki_pages/a.md')).toBeUndefined();
  });
});

describe('putWikiPage', () => {
  it('posts the page as a multipart file, overwriting', async () => {
    const seen: { overwrite: string | null; body: string } = { overwrite: null, body: '' };
    server.use(
      http.post(LIST, async ({ request }) => {
        seen.overwrite = new URL(request.url).searchParams.get('overwrite');
        seen.body = await request.text();
        return HttpResponse.json({ ok: true });
      }),
    );
    await putWikiPage('00000007-0000-4000-8001-000000000000', 'w/wiki_pages/a.md', '# New');
    expect(seen.overwrite).toBe('true');
    // One multipart part named `file`. (Its file name and bytes do not survive
    // jsdom's Blob crossing into undici's FormData here, so they are not
    // asserted; the editing journey, DWIKI-009, reads the saved page back.)
    expect(seen.body).toContain('name="file"');
  });
});
