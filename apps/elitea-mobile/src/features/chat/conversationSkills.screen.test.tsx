import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, render, screen, waitFor } from '@testing-library/react-native';
import type { ReactElement } from 'react';

import { fetchConversationSkills, skillPinErrorText, SkillPinError } from '@/api/queries/conversationSkills';
import { ParticipantsSheet } from '@/features/chat/ParticipantsSheet';
import { __resetSessionForTests, setCredential, setSession } from '@/state/session';
import { FAKE_ORIGIN, fakeServer, type FakeServer } from '@/test/fakeServer';
import { gid } from '@/test/ids';

jest.mock('react-native-safe-area-context', () => require('react-native-safe-area-context/jest/mock').default);
jest.mock('expo-secure-store', () => require('@/test/fakeSecureStore').fakeSecureStoreModule());
jest.mock('@/theme/brandStore', () => ({ useBrandTheme: () => null }));
jest.mock('@/theme/brandFonts', () => ({ useBrandFontFamily: () => undefined }));

// ADR-0050 amendment 1, A1.3: the Skills section sits below Participants, never among them.
const P = gid(7);
const me = { id: gid(1), entity_name: 'user', entity_meta: { id: gid(5) }, entity_settings: {}, meta: {} };
const PINS = `/elitea_core/conversation_skills/prompt_lib/${gid(7)}/${gid(3)}`;
const pin = (id: number, name: string, extra: object = {}) => ({
  id: gid(id),
  kind: 'project',
  skill_id: gid(100 + id),
  name,
  description: '',
  trust: { state: 'trusted' },
  available: true,
  pinned_by: gid(5),
  pinned_at: '2026-11-16T10:00:00Z',
  ...extra,
});

let queries: QueryClient;
let server: FakeServer;
const withQueries = (ui: ReactElement) => <QueryClientProvider client={queries}>{ui}</QueryClientProvider>;
const sheet = () => (
  <ParticipantsSheet visible onClose={() => {}} projectId={P} conversationId={gid(3)} participants={[me] as never[]} selfUserId={gid(5)} offline={false} onChanged={() => {}} />
);

beforeEach(() => {
  __resetSessionForTests();
  setSession({ hydrated: true, serverOrigin: FAKE_ORIGIN, projectId: P });
  setCredential({ kind: 'pat', token: 't' });
  server = fakeServer();
  globalThis.fetch = ((input: RequestInfo, init?: RequestInit) => server.fetch(new Request(input, init))) as typeof fetch;
  queries = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: Infinity } } });
});
afterEach(() => queries.clear());

it('lists the pinned skills in their own section, with an untrusted note, and keeps them out of the participants', async () => {
  server.on('GET', PINS, {
    status: 200,
    body: { rows: [pin(1, 'Triage'), pin(2, 'Forked', { trust: { state: 'untrusted' } })], total: 2, max: 5 },
  });
  await render(withQueries(sheet()));
  expect(await screen.findByText(/^skills \(2\)/i)).toBeTruthy();
  expect(screen.getByText('Triage')).toBeTruthy();
  expect(screen.getByText(/Untrusted/)).toBeTruthy();
  // The participant list holds the person only.
  expect(screen.getAllByText(/\(you\)|Person/).length).toBeGreaterThan(0);
});

it('leaves the section out when the workspace has no conversation skills', async () => {
  await render(withQueries(sheet()));
  await waitFor(() => expect(server.requests.some((r) => r.url.pathname.endsWith(`/conversation_skills/prompt_lib/${gid(7)}/${gid(3)}`))).toBe(true));
  expect(screen.queryByText(/^skills \(/i)).toBeNull();
});

it('removes a pin', async () => {
  server.on('GET', PINS, { status: 200, body: { rows: [pin(1, 'Triage')], total: 1, max: 5 } }, { status: 200, body: { rows: [], total: 0, max: 5 } });
  server.on('DELETE', `/elitea_core/conversation_skill/prompt_lib/${gid(7)}/${gid(3)}/${gid(1)}`, { status: 204 });
  await render(withQueries(sheet()));
  await fireEvent.press(await screen.findByLabelText('Remove Triage from this conversation'));
  await waitFor(() => expect(server.requests.some((r) => r.method === 'DELETE' && r.url.pathname.endsWith(`/conversation_skill/prompt_lib/${gid(7)}/${gid(3)}/${gid(1)}`))).toBe(true));
});

it('adds a project skill that is not pinned yet', async () => {
  server.on('GET', PINS, { status: 200, body: { rows: [pin(1, 'Triage')], total: 1, max: 5 } });
  server.on('GET', `/elitea_core/skills/prompt_lib/${gid(7)}`, {
    status: 200,
    body: { items: [{ id: gid(101), name: 'Triage' }, { id: gid(200), name: 'Release notes' }], page: 1, page_size: 100, total: 2, total_pages: 1 },
  });
  server.on('POST', PINS, { status: 201, body: pin(9, 'Release notes', { skill_id: gid(200) }) });
  await render(withQueries(sheet()));
  await fireEvent.press(await screen.findByText('Add skill'));
  // Triage is pinned already, so only the other skill is offered.
  expect(screen.queryByLabelText('Add Triage')).toBeNull();
  await fireEvent.press(await screen.findByLabelText('Add Release notes'));
  await waitFor(() => {
    const post = server.requests.find((r) => r.method === 'POST');
    expect(post?.body).toBe(JSON.stringify({ skill_id: gid(200) }));
  });
});

it('marks an unpinned foreign skill Untrusted from the listing row, with no per-skill read', async () => {
  server.on('GET', PINS, { status: 200, body: { rows: [], total: 0, max: 5 } });
  server.on('GET', `/elitea_core/skills/prompt_lib/${gid(7)}`, {
    status: 200,
    body: {
      items: [
        { id: gid(300), name: 'Imported', trust: { foreign: true, state: 'untrusted' } },
        { id: gid(301), name: 'Home made', trust: { foreign: false, state: 'not_required' } },
      ],
      page: 1,
      page_size: 100,
      total: 2,
      total_pages: 1,
    },
  });
  await render(withQueries(sheet()));
  await fireEvent.press(await screen.findByText('Add skill'));
  expect(await screen.findByLabelText('Add Imported')).toBeTruthy();
  expect(screen.getAllByText('Untrusted')).toHaveLength(1);
  expect(server.requests.some((r) => r.url.pathname.includes('skill_trust'))).toBe(false);
});

it('says why a pin was refused', async () => {
  expect(skillPinErrorText(new SkillPinError('limit'))).toMatch(/at most five/);
  expect(skillPinErrorText(new SkillPinError('unavailable_skill'))).toMatch(/not available/);
  expect(skillPinErrorText(new SkillPinError('not_allowed'))).toMatch(/can't change/);
  expect(skillPinErrorText(new Error('x'))).toMatch(/Try again/);
  const refused = fakeServer();
  refused.on('GET', PINS, { status: 500 });
  await expect(fetchConversationSkills(P, gid(3), refused.client)).rejects.toMatchObject({ reason: 'failed' });
  const older = fakeServer();
  older.on('GET', PINS, { status: 404 });
  await expect(fetchConversationSkills(P, gid(3), older.client)).resolves.toBeNull();
});

it('says a pin is not applied for the caller who cannot read the skill', async () => {
  server.on('GET', PINS, { status: 200, body: { rows: [pin(1, 'Hidden', { available: false })], total: 1, max: 5 } });
  await render(withQueries(sheet()));
  expect(await screen.findByText(/Not applied for you/)).toBeTruthy();
});

// ADR-0050 amendment 3, decision 3: "Let the model use project skills", on by default, in the Skills section.
it('shows "Let the model use project skills" and turns it off', async () => {
  server.on('GET', PINS, { status: 200, body: { rows: [], total: 0, max: 5, model_skills: true } }, { status: 200, body: { rows: [], total: 0, max: 5, model_skills: false } });
  server.on('PUT', `/elitea_core/conversation_skill_settings/prompt_lib/${gid(7)}/${gid(3)}`, { status: 200, body: { model_skills: false } });
  await render(withQueries(sheet()));
  const toggle = await screen.findByLabelText('Let the model use project skills');
  expect(toggle.props.value).toBe(true);
  await fireEvent(toggle, 'valueChange', false);
  await waitFor(() => expect(server.requests.some((r) => r.method === 'PUT' && r.url.pathname.endsWith(`/conversation_skill_settings/prompt_lib/${gid(7)}/${gid(3)}`))).toBe(true));
  await waitFor(() => expect(screen.getByLabelText('Let the model use project skills').props.value).toBe(false));
});
