/**
 * A `wikis_query` tool from the browser (issue 3994 L3/L4): invoked through
 * the DeepWiki facade naming the wiki toolkit, polled until it ends, and its
 * composed answer read back as text.
 */
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { searchSections } from './sectionSearch';
import { searchSymbols } from './symbolSearch';
import { resultText, runWikiQueryTool, type WikiQueryTarget } from './wikiQueryTool';

const BASE = 'http://elitea.test/api/v2';
const TARGET: WikiQueryTarget = {
  projectId: '00000007-0000-4000-8001-000000000000',
  toolkitId: '00000042-0000-4000-8001-000000000000',
  llmModel: 'gpt-5-mini',
  embeddingModel: 'text-embedding-3-small',
  repoIdentifierOverride: 'acme/svc:main:0123abcd',
};

interface Seen {
  path?: string;
  body?: unknown;
  polls: number;
}

function serve(polls: readonly object[], seen: Seen): void {
  server.use(
    http.post(`${BASE}/deepwiki/tools/:projectId/:toolkit/:tool/invoke`, async ({ request, params }) => {
      seen.path = `${String(params['projectId'])}/${String(params['toolkit'])}/${String(params['tool'])}`;
      seen.body = await request.json();
      return HttpResponse.json({ invocation_id: 'inv-1' }, { status: 202 });
    }),
    http.get(`${BASE}/deepwiki/invocations/:projectId/:toolkit/:tool/:id`, () => {
      const poll = polls[Math.min(seen.polls, polls.length - 1)];
      seen.polls += 1;
      return HttpResponse.json(poll);
    }),
  );
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
});
afterEach(() => {
  resetGeneratedClient();
});

describe('runWikiQueryTool', () => {
  it('names the wiki toolkit and its models, pins the open version, and polls to the end', async () => {
    const seen: Seen = { polls: 0 };
    const composed = JSON.stringify([{ object_type: 'message', result_target: 'response', data: 'the text' }]);
    serve([{ status: 'InProgress' }, { status: 'Completed', result: composed }], seen);
    await expect(runWikiQueryTool(TARGET, 'search_wiki', { query: 'router', k: 8 })).resolves.toBe('the text');
    expect(seen.path).toBe('00000007-0000-4000-8001-000000000000/wikis_query/search_wiki');
    expect(seen.body).toEqual({
      configuration: { parameters: { wikis_toolkit: '00000042-0000-4000-8001-000000000000', llm_model: 'gpt-5-mini', embedding_model: 'text-embedding-3-small' } },
      parameters: { query: 'router', k: 8, repo_identifier_override: 'acme/svc:main:0123abcd' },
    });
    expect(seen.polls).toBe(2);
  });

  it('sends no model or pin the target does not have', async () => {
    const seen: Seen = { polls: 0 };
    serve([{ status: 'Completed', result: 'plain' }], seen);
    await runWikiQueryTool({ projectId: '00000007-0000-4000-8001-000000000000', toolkitId: '00000042-0000-4000-8001-000000000000', llmModel: '', embeddingModel: undefined }, 'search_wiki', { query: 'x' });
    expect(seen.body).toEqual({ configuration: { parameters: { wikis_toolkit: '00000042-0000-4000-8001-000000000000' } }, parameters: { query: 'x' } });
  });

  it('throws the provider message of a failed run', async () => {
    serve([{ status: 'Error', result: 'No wiki index found' }], { polls: 0 });
    await expect(runWikiQueryTool(TARGET, 'search_wiki', { query: 'x' })).rejects.toThrow('No wiki index found');
  });

  it('stops when aborted', async () => {
    serve([{ status: 'InProgress' }], { polls: 0 });
    const controller = new AbortController();
    const run = runWikiQueryTool(TARGET, 'search_wiki', { query: 'x' }, controller.signal);
    controller.abort();
    await expect(run).rejects.toThrow();
  });
});

describe('resultText', () => {
  it('reads the composed object list, one object, or bare text', () => {
    expect(resultText(JSON.stringify([{ data: 'a' }, { data: 'b' }, { data: 3 }]))).toBe('a\nb');
    expect(resultText(JSON.stringify({ data: 'one' }))).toBe('one');
    expect(resultText(JSON.stringify('quoted'))).toBe('quoted');
    expect(resultText('not json')).toBe('not json');
    expect(resultText(JSON.stringify({ other: 1 }))).toBe('');
  });
});

describe('the two searches', () => {
  it('ask search_wiki and search_symbols and read their hits', async () => {
    const seen: Seen = { polls: 0 };
    serve(
      [{ status: 'Completed', result: '1. <wiki_page: wiki_pages/a/b.md#c> — B › C (score 1.0000)\n   text' }],
      seen,
    );
    await expect(searchSections(TARGET, 'b')).resolves.toEqual([{ pageId: 'a/b', slug: 'c', place: 'B › C', snippet: 'text' }]);
    expect(seen.path).toBe('00000007-0000-4000-8001-000000000000/wikis_query/search_wiki');

    const symbols: Seen = { polls: 0 };
    serve([{ status: 'Completed', result: '1. `Router` (class) <code_source: r.go:L1-L9> [2 refs]' }], symbols);
    await expect(searchSymbols(TARGET, 'Router')).resolves.toMatchObject([{ name: 'Router', path: 'r.go', startLine: 1, endLine: 9 }]);
    expect(symbols.path).toBe('00000007-0000-4000-8001-000000000000/wikis_query/search_symbols');
    expect(symbols.body).toMatchObject({ parameters: { query: 'Router', k: 8 } });
  });
});
