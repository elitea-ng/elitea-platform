/**
 * The search client (issue 3988). Under test there is no `Worker`, so this is
 * the in-thread path a browser that refuses a worker takes: same protocol,
 * same answers.
 */
import { describe, expect, it } from 'vitest';

import { createSearchClient } from './searchClient';

const SECTION = { pageId: 'a', pageTitle: 'A', path: [], slug: 'setup', heading: 'Setup', text: 'Install the tool.' };

describe('createSearchClient', () => {
  it('indexes, answers, and resets without a worker', async () => {
    const client = createSearchClient();
    client.add([SECTION]);
    expect((await client.query('tool', 5))?.map((hit) => hit.slug)).toEqual(['setup']);
    client.reset();
    expect(await client.query('tool', 5)).toEqual([]);
    client.dispose();
  });

  it('answers an overtaken query with null, never with stale hits', async () => {
    const client = createSearchClient();
    client.add([SECTION]);
    const first = client.query('inst', 5);
    const second = client.query('tool', 5);
    expect(await first).toBeNull();
    expect((await second)?.length).toBe(1);
  });
});
