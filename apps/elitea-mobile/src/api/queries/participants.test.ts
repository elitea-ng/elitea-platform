import { agentParticipantRow, applicationDetail, candidatesPage } from '@/api/__fixtures__/chat11';
import { fetchAgentVersion } from '@/api/queries/agents';
import {
  ParticipantError,
  addAgentParticipant,
  addPeopleInBatches,
  addPersonParticipant,
  fetchParticipantCandidates,
  fetchTeamCandidates,
  participantErrorText,
  removeParticipant,
  wholeTeamOutcomeText,
} from '@/api/queries/participants';
import { prepareTurn } from '@/api/queries/sendMessage';
import { chatTarget } from '@/features/chat/messageModel';
import { clearTargets, getTarget, setTarget, targetKey } from '@/features/chat/targetStore';
import { endSession } from '@/security/endSession';
import { __resetSessionForTests, setCredential, setSession } from '@/state/session';
import { FAKE_ORIGIN, fakeServer } from '@/test/fakeServer';
import { gid } from '@/test/ids';

jest.mock('expo-secure-store', () => require('@/test/fakeSecureStore').fakeSecureStoreModule());

const UUID = '6f1c2b9e-0a7d-4c3e-9b1a-2d4e6f8a0b1c';

beforeEach(() => {
  __resetSessionForTests();
  clearTargets();
  setSession({ serverOrigin: FAKE_ORIGIN, projectId: gid(7) });
  setCredential({ kind: 'pat', token: 't' });
});

describe('agent version (getApplication)', () => {
  it('reads the current version id and its internal tools', async () => {
    const server = fakeServer();
    server.on('GET', `/elitea_core/application/prompt_lib/${gid(7)}/${gid(31)}`, { status: 200, body: applicationDetail(gid(31), gid(310)) });
    await expect(fetchAgentVersion(gid(7), gid(31), server.client)).resolves.toEqual({
      versionId: gid(310),
      internalTools: ['attachments', 'ask_user'],
      iconPath: null,
      starters: [],
      welcomeMessage: null,
    });
  });

  it('reads the icon, the conversation starters (strings only, at most four) and the welcome message', async () => {
    const server = fakeServer();
    const detail = applicationDetail(gid(31), gid(310));
    const body = {
      ...detail,
      version_details: {
        ...detail.version_details,
        meta: { ...detail.version_details.meta, icon_meta: { name: 'a.png', url: '/icons/7/a.png' } },
        conversation_starters: ['  First  ', 2, '', 'Second', 'Third', 'Fourth', 'Fifth'],
        welcome_message: '  Hi there.  ',
      },
    };
    server.on('GET', `/elitea_core/application/prompt_lib/${gid(7)}/${gid(31)}`, { status: 200, body });
    await expect(fetchAgentVersion(gid(7), gid(31), server.client)).resolves.toMatchObject({
      iconPath: '/icons/7/a.png',
      starters: ['First', 'Second', 'Third', 'Fourth'],
      welcomeMessage: 'Hi there.',
    });
  });
});

describe('addAgentParticipant', () => {
  it('pins the agent to its current version', async () => {
    const server = fakeServer();
    server.on('GET', `/elitea_core/application/prompt_lib/${gid(7)}/${gid(31)}`, { status: 200, body: applicationDetail(gid(31), gid(310)) });
    server.on('POST', `/elitea_core/participants/prompt_lib/${gid(7)}/${gid(42)}`, { status: 200, body: [agentParticipantRow(5, gid(31), gid(310))] });
    const row = await addAgentParticipant(gid(7), gid(42), { id: gid(31), name: 'Approver' }, server.client);
    expect(row.id).toBe(gid(5));
    const post = server.requests.find((r) => r.method === 'POST')!;
    expect(JSON.parse(post.body!)).toEqual([
      { entity_name: 'application', entity_meta: { id: gid(31), project_id: gid(7), name: 'Approver' }, entity_settings: { version_id: gid(310) } },
    ]);
  });

  it('refuses an agent without a version and adds nothing', async () => {
    const server = fakeServer();
    const { version_details: _, ...noVersion } = applicationDetail(gid(31), gid(310));
    server.on('GET', `/elitea_core/application/prompt_lib/${gid(7)}/${gid(31)}`, { status: 200, body: noVersion });
    await expect(addAgentParticipant(gid(7), gid(42), { id: gid(31), name: 'Approver' }, server.client)).rejects.toMatchObject({ reason: 'no_version' });
    expect(server.requests.some((r) => r.method === 'POST')).toBe(false);
  });

  it('maps a 403 to "not allowed" and an older server to "not available"', async () => {
    const server = fakeServer();
    server.on('GET', `/elitea_core/application/prompt_lib/${gid(7)}/${gid(31)}`, { status: 200, body: applicationDetail(gid(31), gid(310)) });
    server.on('POST', `/elitea_core/participants/prompt_lib/${gid(7)}/${gid(42)}`, { status: 403, body: { error: 'forbidden' } });
    const forbidden = await addAgentParticipant(gid(7), gid(42), { id: gid(31), name: 'Approver' }, server.client).catch((e: unknown) => e);
    expect(forbidden).toBeInstanceOf(ParticipantError);
    expect(participantErrorText(forbidden)).toBe("You can't change who is in this conversation.");
    server.on('POST', `/elitea_core/participants/prompt_lib/${gid(7)}/${gid(42)}`, { status: 404, body: { error: 'not found' } });
    await expect(addAgentParticipant(gid(7), gid(42), { id: gid(31), name: 'Approver' }, server.client)).rejects.toMatchObject({ reason: 'not_available' });
  });
});

describe('people', () => {
  it('adds a person by USER id', async () => {
    const server = fakeServer();
    server.on('POST', `/elitea_core/participants/prompt_lib/${gid(7)}/${gid(42)}`, {
      status: 200,
      body: [{ id: gid(6), entity_name: 'user', entity_meta: { id: gid(42) }, meta: { user_name: 'Bob' } }],
    });
    await addPersonParticipant(gid(7), gid(42), { userId: gid(42), name: 'Bob' }, server.client);
    expect(JSON.parse(server.requests[0].body!)).toEqual([{ entity_name: 'user', entity_meta: { id: gid(42), user_name: 'Bob' } }]);
  });

  it('lists candidates with the search on the server, and reads "none offered" from an older one', async () => {
    const server = fakeServer();
    server.on('GET', `/elitea_core/participant_candidates/prompt_lib/${gid(7)}/${gid(42)}`, {
      status: 200,
      body: candidatesPage([
        { user_id: gid(42), name: 'Bob', email: 'bob@example.com', already_participant: false },
        { user_id: gid(9), name: 'Alice Smith', already_participant: true },
      ], 'c2'),
    });
    const page = await fetchParticipantCandidates(gid(7), gid(42), ' bo ', null, server.client);
    expect(server.requests[0].url.searchParams.get('q')).toBe('bo');
    expect(server.requests[0].url.searchParams.get('type')).toBe('user');
    expect(page).toEqual({
      nextCursor: 'c2',
      rows: [
        { userId: gid(42), name: 'Bob', email: 'bob@example.com', alreadyParticipant: false },
        { userId: gid(9), name: 'Alice Smith', email: null, alreadyParticipant: true },
      ],
    });
    server.on('GET', `/elitea_core/participant_candidates/prompt_lib/${gid(7)}/${gid(42)}`, { status: 404, body: { error: 'not found' } });
    await expect(fetchParticipantCandidates(gid(7), gid(42), '', null, server.client)).resolves.toBeNull();
  });

  it('removes a participant by its row id (204), and treats an already-gone one as removed', async () => {
    const server = fakeServer();
    server.on('DELETE', `/elitea_core/participant/prompt_lib/${gid(7)}/${gid(42)}/${gid(6)}`, { status: 204 });
    await removeParticipant(gid(7), gid(42), gid(6), server.client);
    expect(server.requests[0]).toMatchObject({ method: 'DELETE' });
    server.on('DELETE', `/elitea_core/participant/prompt_lib/${gid(7)}/${gid(42)}/${gid(6)}`, { status: 404, body: { error: 'gone' } });
    await expect(removeParticipant(gid(7), gid(42), gid(6), server.client)).resolves.toBeUndefined();
    await expect(removeParticipant(gid(7), gid(42), '0', server.client)).rejects.toMatchObject({ reason: 'invalid' });
  });
});

describe('the chosen agent', () => {
  it('a send goes to the chosen participant', () => {
    const detail = {
      participants: [
        { id: gid(1), entity_name: 'user', entity_meta: { id: gid(9) } },
        agentParticipantRow(2, gid(30), gid(300)),
        agentParticipantRow(5, gid(31), gid(310)),
      ],
    };
    const key = targetKey(gid(7), gid(42));
    setTarget(key, gid(5));
    const target = chatTarget(detail, { targetParticipantId: getTarget(key) });
    if (!target.ok || target.kind !== 'agent') throw new Error('expected an agent target');
    const body = JSON.parse(
      prepareTurn({ projectId: gid(7), conversationUuid: UUID, participantId: target.participantId, questionId: '0b7e5d3a-1c2f-4e6a-8b9d-0a1b2c3d4e5f', userInput: 'hi' }).bodyJson,
    );
    expect(body.participant_id).toBe(gid(5));
  });

  it('is forgotten when the session ends', async () => {
    setTarget(targetKey(gid(7), gid(42)), gid(5));
    await endSession({ reason: 'user_logout' });
    expect(getTarget(targetKey(gid(7), gid(42)))).toBeNull();
  });
});

describe('whole team (#3964)', () => {
  const CANDIDATES = `/elitea_core/participant_candidates/prompt_lib/${gid(7)}/${gid(3)}`;
  const row = (id: number, here = false) => ({ user_id: gid(id), name: `Person ${id}`, already_participant: here });

  it('walks every cursor page and keeps only people who are not here yet', async () => {
    const server = fakeServer();
    server.on(
      'GET',
      CANDIDATES,
      { status: 200, body: candidatesPage([row(1), row(2, true)], 'c2') },
      { status: 200, body: candidatesPage([row(3), row(1)], 'c3') },
      { status: 200, body: candidatesPage([row(4)]) },
    );
    const found = await fetchTeamCandidates(gid(7), gid(3), server.client);
    expect(found?.complete).toBe(true);
    expect(found?.people.map((p) => p.userId)).toEqual([gid(1), gid(3), gid(4)]);
    // The second and third request carry the cursor the page before named.
    expect(server.requests.map((r) => r.url.searchParams.get('cursor'))).toEqual([null, 'c2', 'c3']);
  });

  it('stops at the page bound and says the team is incomplete', async () => {
    const server = fakeServer();
    server.on('GET', CANDIDATES, { status: 200, body: candidatesPage([row(1)], 'more') });
    const found = await fetchTeamCandidates(gid(7), gid(3), server.client, undefined, 3);
    expect(server.requests).toHaveLength(3);
    expect(found?.complete).toBe(false);
  });

  it('is null when the server has no candidate list, and keeps what it read when a later page fails', async () => {
    const none = fakeServer();
    none.on('GET', CANDIDATES, { status: 404 });
    await expect(fetchTeamCandidates(gid(7), gid(3), none.client)).resolves.toBeNull();
    const broken = fakeServer();
    broken.on('GET', CANDIDATES, { status: 200, body: candidatesPage([row(1)], 'c2') }, { status: 500 });
    const found = await fetchTeamCandidates(gid(7), gid(3), broken.client);
    expect(found).toEqual({ people: [{ userId: gid(1), name: 'Person 1' }], complete: false });
  });

  it('adds 250 people in batches of 100, 100 and 50, and reports progress', async () => {
    const server = fakeServer();
    server.on('POST', `/elitea_core/participants/prompt_lib/${gid(7)}/${gid(3)}`, { status: 200, body: [] });
    const people = Array.from({ length: 250 }, (_, i) => ({ userId: gid(i + 1), name: `Person ${i + 1}` }));
    const seen: number[] = [];
    const result = await addPeopleInBatches(gid(7), gid(3), people, (done) => seen.push(done), server.client);
    expect(server.requests.map((r) => (JSON.parse(r.body ?? '[]') as unknown[]).length)).toEqual([100, 100, 50]);
    expect(seen).toEqual([100, 200, 250]);
    expect(result).toMatchObject({ added: 250, failed: 0 });
  });

  it('counts a refused batch as not added, goes on with the next one, and says so', async () => {
    const server = fakeServer();
    server.on('POST', `/elitea_core/participants/prompt_lib/${gid(7)}/${gid(3)}`, { status: 200, body: [] }, { status: 500 });
    const people = Array.from({ length: 150 }, (_, i) => ({ userId: gid(i + 1), name: `Person ${i + 1}` }));
    const result = await addPeopleInBatches(gid(7), gid(3), people, undefined, server.client);
    expect(result).toMatchObject({ added: 100, failed: 50 });
    expect(wholeTeamOutcomeText(result, 150, true)).toBe('Added 100 of 150 people. 50 could not be added.');
  });

  it('says nothing when all were added, and explains a cut-short walk and a total refusal', () => {
    expect(wholeTeamOutcomeText({ added: 5, failed: 0, firstError: undefined }, 5, true)).toBeNull();
    expect(wholeTeamOutcomeText({ added: 5, failed: 0, firstError: undefined }, 5, false)).toContain('Open Add people again');
    expect(wholeTeamOutcomeText({ added: 0, failed: 5, firstError: new ParticipantError('not_allowed', 403) }, 5, true)).toBe(
      "You can't change who is in this conversation.",
    );
  });
});
