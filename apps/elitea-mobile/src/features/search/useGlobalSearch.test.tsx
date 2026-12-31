import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, renderHook, waitFor } from '@testing-library/react-native';
import type { ReactNode } from 'react';

import { discoveryDocument13 } from '@/api/__fixtures__/nativeClient';
import { publicList } from '@/api/__fixtures__/discover13';
import { DiscoveryDocumentSchema } from '@/api/discovery';
import { AGENT_SEARCH_DEBOUNCE_MS, useGlobalSearch } from '@/features/search/useGlobalSearch';
import { __resetSessionForTests, setCredential, setSession } from '@/state/session';
import { __resetWorkspaceInfoForTests, setWorkspaceInfo } from '@/state/workspaceInfo';
import { FAKE_ORIGIN, fakeServer, type FakeServer } from '@/test/fakeServer';
import { gid } from '@/test/ids';

jest.mock('react-native-safe-area-context', () => require('react-native-safe-area-context/jest/mock').default);
jest.mock('expo-secure-store', () => require('@/test/fakeSecureStore').fakeSecureStoreModule());
// The device's index and the conversation lists: not what this is about.
jest.mock('@/api/queries/conversations', () => ({
  useConversations: () => ({ data: { pages: [{ rows: [] }] } }),
  useLocalWorkConversations: () => ({ data: { pages: [{ rows: [] }] } }),
  flattenConversationPages: (pages: { rows: unknown[] }[] | undefined) => (pages ?? []).flatMap((page) => page.rows),
}));
const mockChatSearch = jest.fn();
jest.mock('@/features/chats/useChatListData', () => ({
  useConversationSearch: (_project: unknown, query: string, kind: string) => {
    mockChatSearch(query, kind);
    return null;
  },
}));
jest.mock('@/sync/appConversationOps', () => ({ useConversationOverlay: () => new Map() }));

const P = gid(90501);
const LIST = '/elitea_core/public_applications/prompt_lib';
let server: FakeServer;
const wrapper = ({ children }: { children: ReactNode }) => <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>{children}</QueryClientProvider>;

beforeEach(() => {
  __resetSessionForTests();
  __resetWorkspaceInfoForTests();
  mockChatSearch.mockClear();
  server = fakeServer();
  globalThis.fetch = ((input: RequestInfo, init?: RequestInit) => server.fetch(new Request(input, init))) as typeof fetch;
  server.on('GET', LIST, { status: 200, body: publicList });
  setSession({ hydrated: true, serverOrigin: FAKE_ORIGIN, projectId: P });
  setCredential({ kind: 'pat', token: 't' });
});
const speak = (contract: string) =>
  setWorkspaceInfo({ origin: FAKE_ORIGIN, discovery: DiscoveryDocumentSchema.parse(discoveryDocument13({ client_contract: contract })) });

describe('the one search over chats and agents', () => {
  it('asks the Marketplace nothing while nothing is typed', async () => {
    speak('1.3');
    const { result } = await renderHook(() => useGlobalSearch({ projectId: P, query: '', now: Date.now() }), { wrapper });
    expect(result.current.agentStatus).toBe('idle');
    expect(result.current.chats).toEqual([]);
    expect(server.requests.some((r) => r.url.searchParams.has('query'))).toBe(false);
  });

  it('asks the on-device index for the chats of the typed words, and for Local work threads only where the workspace has them', async () => {
    speak('1.3');
    await renderHook(() => useGlobalSearch({ projectId: P, query: 'plan', now: Date.now() }), { wrapper });
    expect(mockChatSearch).toHaveBeenCalledWith('plan', 'chat');
    expect(mockChatSearch).toHaveBeenCalledWith('', 'local_work');
    mockChatSearch.mockClear();
    speak('1.8');
    await renderHook(() => useGlobalSearch({ projectId: P, query: 'plan', now: Date.now() }), { wrapper });
    expect(mockChatSearch).toHaveBeenCalledWith('plan', 'local_work');
  });

  it('is not offered the Marketplace below client contract 1.3, and says so by its status', async () => {
    speak('1.2');
    const { result } = await renderHook(() => useGlobalSearch({ projectId: P, query: 'travel', now: Date.now() }), { wrapper });
    expect(result.current.agentStatus).toBe('unavailable');
    expect(server.requests.some((r) => r.url.searchParams.has('query'))).toBe(false);
  });

  it('asks the server for agents once typing pauses, and only for the last word', async () => {
    speak('1.3');
    const { result, rerender } = await renderHook((query: string) => useGlobalSearch({ projectId: P, query, now: Date.now() }), { wrapper, initialProps: 'tra' });
    await rerender('travel');
    expect(result.current.agentStatus).toBe('loading');
    await waitFor(() => expect(server.requests.some((r) => r.url.searchParams.get('query') === 'travel')).toBe(true), { timeout: AGENT_SEARCH_DEBOUNCE_MS * 5 });
    expect(server.requests.some((r) => r.url.searchParams.get('query') === 'tra')).toBe(false);
    await act(async () => {});
  });
});
