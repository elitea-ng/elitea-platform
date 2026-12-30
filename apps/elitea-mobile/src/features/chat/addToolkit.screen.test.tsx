import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, render, screen, waitFor } from '@testing-library/react-native';
import { Alert } from 'react-native';
import type { ReactElement } from 'react';

import { ParticipantsSheet } from '@/features/chat/ParticipantsSheet';
import { __resetSessionForTests, setCredential, setSession } from '@/state/session';
import { FAKE_ORIGIN, fakeServer, type FakeServer } from '@/test/fakeServer';
import { gid } from '@/test/ids';

jest.mock('react-native-safe-area-context', () => require('react-native-safe-area-context/jest/mock').default);
jest.mock('expo-secure-store', () => require('@/test/fakeSecureStore').fakeSecureStoreModule());
jest.mock('@/theme/brandStore', () => ({ useBrandTheme: () => null }));
jest.mock('@/theme/brandFonts', () => ({ useBrandFontFamily: () => undefined }));

const P = gid(7);
const me = { id: gid(1), entity_name: 'user', entity_meta: { id: gid(5) }, entity_settings: {}, meta: {} };
const TOOLKITS = `/elitea_core/tools/prompt_lib/${gid(7)}`;
const ADD = `/elitea_core/participants/prompt_lib/${gid(7)}/${gid(3)}`;
const row = (id: number, name: string, type = 'web') => ({ id: gid(id), name, type, description: '' });

let queries: QueryClient;
let server: FakeServer;
let onChanged: jest.Mock;
const withQueries = (ui: ReactElement) => <QueryClientProvider client={queries}>{ui}</QueryClientProvider>;
const helper = { id: gid(2), entity_name: 'application', entity_meta: { id: gid(20) }, entity_settings: {}, meta: { name: 'Helper' } };
const jira = { id: gid(4), entity_name: 'toolkit', entity_meta: { id: gid(41) }, entity_settings: {}, meta: { name: 'Jira' } };
const sheet = () => (
  <ParticipantsSheet visible onClose={() => {}} projectId={P} conversationId={gid(3)} participants={[me, helper, jira] as never[]} selfUserId={gid(5)} offline={false} onChanged={onChanged} />
);
const adds = () => server.requests.filter((r) => r.method === 'POST' && r.url.pathname.endsWith(`/participants/prompt_lib/${gid(7)}/${gid(3)}`));

beforeEach(() => {
  __resetSessionForTests();
  setSession({ hydrated: true, serverOrigin: FAKE_ORIGIN, projectId: P });
  setCredential({ kind: 'pat', token: 't' });
  server = fakeServer();
  globalThis.fetch = ((input: RequestInfo, init?: RequestInit) => server.fetch(new Request(input, init))) as typeof fetch;
  queries = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: Infinity } } });
  onChanged = jest.fn();
  jest.spyOn(Alert, 'alert').mockImplementation(() => {});
});
afterEach(() => {
  queries.clear();
  jest.restoreAllMocks();
});

async function openToolkits() {
  await render(withQueries(sheet()));
  await fireEvent.press(await screen.findByText('Add toolkit'));
}

it('adds a toolkit of the project, next to an agent, and reads the conversation again', async () => {
  // An agent used as a tool is no toolkit to pick; the one already here cannot be added again.
  server.on('GET', TOOLKITS, { status: 200, body: { rows: [row(40, 'Web search'), row(41, 'Jira', 'jira'), row(42, 'Sub agent', 'application')], total: 3 } });
  server.on('POST', ADD, { status: 200, body: [{ id: gid(9), entity_name: 'toolkit', entity_meta: { id: gid(40) } }] });
  await openToolkits();
  expect(await screen.findByLabelText('Jira, already here')).toBeTruthy();
  expect(screen.queryByText('Sub agent')).toBeNull();
  await fireEvent.press(screen.getByLabelText('Add Web search'));
  await waitFor(() => expect(onChanged).toHaveBeenCalled());
  expect(JSON.parse(adds()[0]?.body ?? '[]')).toEqual([{ entity_name: 'toolkit', entity_meta: { id: gid(40), project_id: P } }]);
  expect(await screen.findByText('Participants')).toBeTruthy();
});

it('says what to do in a project without toolkits', async () => {
  server.on('GET', TOOLKITS, { status: 200, body: { rows: [], total: 0 } });
  await openToolkits();
  expect(await screen.findByText(/no toolkits yet\. Create one on the web/)).toBeTruthy();
});

it('says when the person may not read them', async () => {
  server.on('GET', TOOLKITS, { status: 403, body: {} });
  await openToolkits();
  expect(await screen.findByText("You can't change who is in this conversation.")).toBeTruthy();
});

it('offers to remove a toolkit', async () => {
  await render(withQueries(sheet()));
  await fireEvent.press(await screen.findByLabelText('Remove Jira'));
  expect(Alert.alert).toHaveBeenCalledWith('Remove Jira?', expect.stringContaining('tools can no longer be used'), expect.any(Array));
});
