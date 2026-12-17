/** The worker's message protocol (issue 3988): reset, add, query; only a query is answered. */
import { describe, expect, it } from 'vitest';

import { createSearchIndex } from './searchIndex';
import { answerSearchMessage } from './searchProtocol';

const SECTION = { pageId: 'a', pageTitle: 'A', path: [], slug: 's', heading: 'Setup', text: 'Install the tool.' };

describe('answerSearchMessage', () => {
  it('adds without answering, answers a query with its id, and resets', () => {
    const index = createSearchIndex();
    expect(answerSearchMessage(index, { kind: 'add', sections: [SECTION] })).toBeNull();
    const answer = answerSearchMessage(index, { kind: 'query', id: 7, text: 'inst', limit: 5 });
    expect(answer).toMatchObject({ kind: 'results', id: 7 });
    expect(answer?.hits.map((hit) => hit.slug)).toEqual(['s']);

    expect(answerSearchMessage(index, { kind: 'reset' })).toBeNull();
    expect(answerSearchMessage(index, { kind: 'query', id: 8, text: 'inst', limit: 5 })?.hits).toEqual([]);
  });
});
