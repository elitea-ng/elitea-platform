import { QueryClient } from '@tanstack/react-query';

import { createApiClient } from '@/api/client';
import { defaultSearchToolkit, fetchDefaultSearchToolkit } from '@/api/queries/defaultSearch';
import { __resetSessionForTests, setCredential, setSession } from '@/state/session';
import { gid } from '@/test/ids';

jest.mock('expo-secure-store', () => require('@/test/fakeSecureStore').fakeSecureStoreModule());

const ORIGIN = 'https://ai.example.com';

const PROJECT = gid(90107);

beforeEach(() => {
  __resetSessionForTests();
  setSession({ hydrated: true, serverOrigin: ORIGIN, projectId: gid(90107) });
  setCredential({ kind: 'pat', token: 't' });
});

function clientWith(personalization: unknown, rows: unknown[], toolsStatus = 200) {
  const asked: string[] = [];
  const answer = (status: number, body: unknown) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });
  const fetch = (async (input: RequestInfo | URL) => {
    const path = new URL(input instanceof Request ? input.url : String(input)).pathname;
    asked.push(path);
    return path.endsWith('/social/author') ? answer(200, { id: gid(3), personalization }) : answer(toolsStatus, { rows, total: rows.length });
  }) as typeof globalThis.fetch;
  return { asked, client: createApiClient({ origin: ORIGIN, auth: { kind: 'session' }, fetch }) };
}

const on = { default_web_search_enabled: true };

describe('the web search a new chat starts with', () => {
  it('is the web toolkit of the project, before any other search toolkit', async () => {
    const { client } = clientWith(on, [{ id: gid(8), type: 'tavily' }, { id: gid(7), type: 'web' }]);
    await expect(fetchDefaultSearchToolkit(PROJECT, client)).resolves.toBe(gid(7));
  });

  it.each([[undefined], [null], [{}], [{ default_web_search_enabled: false }], [{ default_web_search_enabled: 'true' }]])(
    'is nothing unless the person turned it on, and the project is not asked (%j)',
    async (personalization) => {
      const { client, asked } = clientWith(personalization, [{ id: gid(7), type: 'web' }]);
      await expect(fetchDefaultSearchToolkit(PROJECT, client)).resolves.toBeNull();
      expect(asked).toHaveLength(1);
    },
  );

  it('is nothing when the project has no search toolkit or refuses the list', async () => {
    await expect(fetchDefaultSearchToolkit(PROJECT, clientWith(on, [{ id: gid(9), type: 'jira' }]).client)).resolves.toBeNull();
    await expect(fetchDefaultSearchToolkit(PROJECT, clientWith(on, [], 403).client)).resolves.toBeNull();
  });

  it('never stops a chat: a failed read answers null', async () => {
    const queryClient = new QueryClient();
    jest.spyOn(queryClient, 'fetchQuery').mockRejectedValue(new Error('offline'));
    await expect(defaultSearchToolkit(queryClient, PROJECT)).resolves.toBeNull();
  });
});
