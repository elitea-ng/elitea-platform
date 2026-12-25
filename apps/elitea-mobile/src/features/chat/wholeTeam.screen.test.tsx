import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react-native';
import { Alert } from 'react-native';
import type { ReactElement } from 'react';

import { candidatesPage } from '@/api/__fixtures__/chat11';
import { ParticipantsSheet } from '@/features/chat/ParticipantsSheet';
import { __resetSessionForTests, setCredential, setSession } from '@/state/session';
import { FAKE_ORIGIN, fakeServer, type FakeServer } from '@/test/fakeServer';
import { gid } from '@/test/ids';

jest.mock('react-native-safe-area-context', () => require('react-native-safe-area-context/jest/mock').default);
jest.mock('expo-secure-store', () => require('@/test/fakeSecureStore').fakeSecureStoreModule());
jest.mock('@/theme/brandStore', () => ({ useBrandTheme: () => null }));
jest.mock('@/theme/brandFonts', () => ({ useBrandFontFamily: () => undefined }));

// #3964: "Whole team (N)" on top of Add people, a snapshot added in batches of 100.
const P = gid(7);
const me = { id: gid(1), entity_name: 'user', entity_meta: { id: gid(5) }, entity_settings: {}, meta: {} };
const CANDIDATES = `/elitea_core/participant_candidates/prompt_lib/${gid(7)}/${gid(3)}`;
const ADD = `/elitea_core/participants/prompt_lib/${gid(7)}/${gid(3)}`;
const person = (id: number, here = false) => ({ user_id: gid(id), name: `Person ${id}`, already_participant: here });

let queries: QueryClient;
let server: FakeServer;
let onChanged: jest.Mock;
const withQueries = (ui: ReactElement) => <QueryClientProvider client={queries}>{ui}</QueryClientProvider>;
const sheet = () => (
  <ParticipantsSheet visible onClose={() => {}} projectId={P} conversationId={gid(3)} participants={[me] as never[]} selfUserId={gid(5)} offline={false} onChanged={onChanged} />
);
const adds = () => server.requests.filter((r) => r.method === 'POST' && r.url.pathname.endsWith(`/participants/prompt_lib/${gid(7)}/${gid(3)}`));

/** Presses the confirmation's button of the given name, as a person would. */
async function confirmWith(button: string) {
  const call = (Alert.alert as jest.Mock).mock.calls.at(-1) as [string, string, { text: string; onPress?: () => void }[]];
  await act(async () => {
    call[2].find((b) => b.text === button)?.onPress?.();
  });
}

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

async function openPeople() {
  await render(withQueries(sheet()));
  await fireEvent.press(await screen.findByText('Add people'));
}

it('shows "Whole team (N)" counting people on every page who are not here yet', async () => {
  server.on('GET', CANDIDATES, { status: 200, body: candidatesPage([person(10), person(11, true), person(12)], 'next') });
  // The page the first one names: the team is read across both.
  server.on('GET', `${CANDIDATES}?cursor=next`, { status: 200, body: candidatesPage([person(13)]) });
  await openPeople();
  expect(await screen.findByLabelText('Whole team (3)')).toBeTruthy();
  expect(screen.getByText('Person 10')).toBeTruthy();
});

it('confirms first, then adds the whole team and goes back to the list', async () => {
  server.on('GET', CANDIDATES, { status: 200, body: candidatesPage([person(10), person(12)]) });
  server.on('POST', ADD, { status: 200, body: [] });
  await openPeople();
  await fireEvent.press(await screen.findByLabelText('Whole team (2)'));
  expect(Alert.alert).toHaveBeenCalledWith('Add 2 people?', expect.stringContaining('not added'), expect.any(Array));
  // Nothing is sent before the person agrees.
  expect(adds()).toHaveLength(0);
  await confirmWith('Add');
  await waitFor(() => expect(adds()).toHaveLength(1));
  expect(JSON.parse(adds()[0]?.body ?? '[]')).toEqual([
    { entity_name: 'user', entity_meta: { id: gid(10), user_name: 'Person 10' } },
    { entity_name: 'user', entity_meta: { id: gid(12), user_name: 'Person 12' } },
  ]);
  await waitFor(() => expect(onChanged).toHaveBeenCalled());
  expect(await screen.findByText('Participants')).toBeTruthy();
});

it('says how many were added when a batch is refused, and stays on the people list', async () => {
  server.on('GET', CANDIDATES, { status: 200, body: candidatesPage([person(10), person(12)]) });
  server.on('POST', ADD, { status: 500 });
  await openPeople();
  await fireEvent.press(await screen.findByLabelText('Whole team (2)'));
  await confirmWith('Add');
  expect(await screen.findByText("That didn't work. Try again.")).toBeTruthy();
  expect(screen.getByText('Add people')).toBeTruthy();
});

it('leaves the row out when everybody is here already', async () => {
  server.on('GET', CANDIDATES, { status: 200, body: candidatesPage([person(11, true)]) });
  await openPeople();
  await screen.findByText('Person 11');
  expect(screen.queryByLabelText(/^Whole team/)).toBeNull();
});
