import { AgentChangedError, fetchEditableAgent, fetchMyAgents, saveAgentText } from '@/api/queries/myAgents';
import { __resetSessionForTests, setCredential, setSession } from '@/state/session';
import { FAKE_ORIGIN, fakeServer } from '@/test/fakeServer';
import { gid } from '@/test/ids';

jest.mock('expo-secure-store', () => require('@/test/fakeSecureStore').fakeSecureStoreModule());

const P = gid(7);
const ME = gid(42);
const LIST = `/elitea_core/applications/prompt_lib/${P}`;
const ONE = `/elitea_core/application/prompt_lib/${P}/${gid(5)}`;
const author = (id: string) => [{ id, name: 'A', email: 'a@example.com' }];
const detail = (over: Record<string, unknown> = {}, version: Record<string, unknown> = {}) => ({
  id: gid(5),
  name: 'Helper',
  description: 'Helps',
  version_details: { id: gid(31), instructions: 'Be kind.', status: 'draft', agent_type: 'openai', meta: {}, ...version },
  ...over,
});

beforeEach(() => {
  __resetSessionForTests();
  setSession({ hydrated: true, serverOrigin: FAKE_ORIGIN, projectId: P });
  setCredential({ kind: 'pat', token: 't' });
});

it('lists the agents the caller wrote, without other people’s and installed ones', async () => {
  const server = fakeServer();
  server.on('GET', LIST, {
    status: 200,
    body: {
      rows: [
        { id: gid(5), name: ' Helper ', description: 'Helps', status: 'published', authors: author(ME.toUpperCase()), meta: null },
        { id: gid(6), name: 'Hers', authors: author(gid(43)), meta: {} },
        { id: gid(8), name: 'Hired', authors: author(ME), meta: { origin_kind: 'installed' } },
        { id: 9, name: 'bad id', authors: author(ME) },
        { id: gid(10), name: 'No authors' },
      ],
    },
  });
  await expect(fetchMyAgents(P, ME, server.client)).resolves.toEqual([{ id: gid(5), name: 'Helper', description: 'Helps', published: true, iconPath: null }]);
  expect(server.requests[0]!.url.searchParams.get('agents_type')).toBe('classic');
});

it('reads on while a page is full', async () => {
  const server = fakeServer();
  const full = Array.from({ length: 100 }, (_, i) => ({ id: gid(1000 + i), name: `A${i}`, authors: author(ME) }));
  server.on('GET', LIST, { status: 200, body: { rows: full } }, { status: 200, body: { rows: [{ id: gid(5), name: 'Last', authors: author(ME) }] } });
  await expect(fetchMyAgents(P, ME, server.client)).resolves.toHaveLength(101);
  expect(server.requests).toHaveLength(2);
});

it.each([
  ['a draft', {}, null],
  ['a published version', { status: 'published' }, 'published'],
  ['a pipeline', { agent_type: 'pipeline' }, 'pipeline'],
  ['an installed agent', { meta: { origin_kind: 'installed' } }, 'installed'],
])('%s is read with whether it can be edited', async (_label, version, readOnly) => {
  const server = fakeServer();
  server.on('GET', ONE, { status: 200, body: detail({}, version) });
  await expect(fetchEditableAgent(P, gid(5), server.client)).resolves.toMatchObject({ versionId: gid(31), instructions: 'Be kind.', readOnly });
});

describe('saving', () => {
  const base = { name: 'Helper', description: 'Helps', instructions: 'Be kind.', versionId: gid(31), readOnly: null };

  it('sends only the three texts, in one request', async () => {
    const server = fakeServer();
    server.on('GET', ONE, { status: 200, body: detail() });
    server.on('PUT', ONE, { status: 201, body: {} });
    await saveAgentText(P, gid(5), base, { name: ' Helper 2 ', description: 'Helps', instructions: 'Be brief.' }, server.client);
    expect(JSON.parse(server.requests[1]!.body ?? '{}')).toEqual({ name: 'Helper 2', description: 'Helps', version: { id: gid(31), instructions: 'Be brief.' } });
  });

  it.each([
    ['its instructions', detail({}, { instructions: 'Edited on the web.' })],
    ['its version', detail({}, { id: gid(32) })],
    ['its publish state', detail({}, { status: 'published' })],
  ])('writes nothing when somebody changed %s meanwhile', async (_label, body) => {
    const server = fakeServer();
    server.on('GET', ONE, { status: 200, body });
    await expect(saveAgentText(P, gid(5), base, { ...base, instructions: 'Mine.' }, server.client)).rejects.toBeInstanceOf(AgentChangedError);
    expect(server.requests.map((r) => r.method)).toEqual(['GET']);
  });
});
