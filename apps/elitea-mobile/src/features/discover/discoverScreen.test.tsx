import { QueryClient, QueryClientProvider, type InfiniteData } from '@tanstack/react-query';
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react-native';
import type { ReactElement } from 'react';

import { addedPublicAgent, createdConversation, publicDetail, publicList } from '@/api/__fixtures__/discover13';
import { discoveryDocument11, discoveryDocument13 } from '@/api/__fixtures__/nativeClient';
import { DiscoveryDocumentSchema } from '@/api/discovery';
import { publicAgentPageOf, type PublicAgentPage } from '@/api/queries/discover';
import PublicAgentScreen from '@/app/(app)/discover/[id]';
import DiscoverScreen from '@/app/(app)/(tabs)/discover/index';
import { monogramOf } from '@/features/discover/AgentIcon';
import { readHandoff } from '@/features/intents/intentHandoff';
import { __resetSessionForTests, setCredential, setSession } from '@/state/session';
import { __resetWorkspaceInfoForTests, setWorkspaceInfo } from '@/state/workspaceInfo';
import { FAKE_ORIGIN, fakeServer, type FakeServer } from '@/test/fakeServer';
import { AGENT, OTHER_PROJECT, OTHER_VERSION, VERSION, gid } from '@/test/ids';

const mockPush = jest.fn();
const mockReplace = jest.fn();
const mockBack = jest.fn();
let mockParams: Record<string, string> = {};
/** The options the screen last gave its navigation bar (the native search field, the layout button). */
let mockHeader: Record<string, any> = {};
jest.mock('expo-router', () => ({ useIsFocused: () => true,
  router: {
    push: (...args: unknown[]) => mockPush(...args),
    replace: (...args: unknown[]) => mockReplace(...args),
    back: () => mockBack(),
  },
  useLocalSearchParams: () => mockParams,
  Stack: {
    Screen: ({ options }: { options: Record<string, unknown> }) => {
      mockHeader = options;
      return null;
    },
  },
}));
/** The navigation bar's one action, whichever form the platform gives it (native bar item or kit button). */
function headerAction(): { label: string; onPress: () => void } {
  const items = mockHeader.unstable_headerRightItems?.();
  if (items) return { label: items[0].accessibilityLabel, onPress: items[0].onPress };
  const button = mockHeader.headerRight().props.children[0];
  return { label: button.props.accessibilityLabel, onPress: button.props.onPress };
}
// Icons are downloaded with redirects refused (expo/fetch, redirect: 'error'), never handed to <Image> as a URL.
const mockExpoFetch = jest.fn();
jest.mock('expo/fetch', () => ({ fetch: (...args: unknown[]) => mockExpoFetch(...args) }));
const PNG_BYTES = new Uint8Array([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0, 0, 0, 0x0d]);
const PNG_DATA = `data:image/png;base64,${btoa(String.fromCharCode(...PNG_BYTES))}`;
const pngAnswer = () => new Response(PNG_BYTES as unknown as BodyInit, { status: 200, headers: { 'Content-Type': 'image/png' } });
jest.mock('react-native-safe-area-context', () => require('react-native-safe-area-context/jest/mock').default);
let mockUuid = 0;
jest.mock('expo-crypto', () => ({ randomUUID: () => `00000000-0000-4000-8000-${String(++mockUuid).padStart(12, '0')}` }));
jest.mock('expo-secure-store', () => require('@/test/fakeSecureStore').fakeSecureStoreModule());
// The active project: Alice's personal project in the capture.
jest.mock('@/features/projects/useProjectSelection', () => ({
  useProjectSelection: () => ({
    projectId: require('@/test/ids').gid(90501),
    project: { id: require('@/test/ids').gid(90501), name: 'project_user_8', suspended: false },
    noProject: false,
    isLoading: false,
    error: null,
  }),
}));
jest.mock('@/state/selfIdentity', () => ({ useSelfUserId: () => require('@/test/ids').gid(42), usePersonalProjectId: () => require('@/test/ids').gid(90501) }));

const P = gid(90501);
const LIST = '/elitea_core/public_applications/prompt_lib';
const CREATE = `/elitea_core/conversations/prompt_lib/${P}`;
const ADD = `/elitea_core/participants/prompt_lib/${P}/${createdConversation.id}`;

function install(contract: '1.1' | '1.3'): FakeServer {
  const server = fakeServer();
  globalThis.fetch = ((input: RequestInfo, init?: RequestInit) => server.fetch(new Request(input, init))) as typeof fetch;
  server.on('GET', LIST, { status: 200, body: publicList });
  server.on('GET', `/elitea_core/public_application/prompt_lib/${AGENT}/v1`, { status: 200, body: publicDetail });
  server.on('POST', CREATE, { status: 201, body: createdConversation });
  server.on('POST', ADD, { status: 200, body: addedPublicAgent });
  setWorkspaceInfo({ origin: FAKE_ORIGIN, discovery: DiscoveryDocumentSchema.parse(contract === '1.3' ? discoveryDocument13() : discoveryDocument11()) });
  return server;
}

let queries: QueryClient;
function withQueries(ui: ReactElement) {
  return <QueryClientProvider client={queries}>{ui}</QueryClientProvider>;
}

beforeEach(() => {
  __resetSessionForTests();
  __resetWorkspaceInfoForTests();
  mockPush.mockReset();
  mockReplace.mockReset();
  mockBack.mockReset();
  mockParams = {};
  mockExpoFetch.mockReset();
  mockExpoFetch.mockImplementation(async () => pngAnswer());
  queries = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: Infinity } } });
  setSession({ hydrated: true, serverOrigin: FAKE_ORIGIN, projectId: P });
  setCredential({ kind: 'pat', token: 't' });
});
afterEach(() => {
  queries.clear();
});

/** The onPress a host element's Pressable carries, to call it without a render in between. */
function pressHandlerOf(element: { unstable_fiber?: unknown }): () => void {
  type Fiber = { memoizedProps?: { onPress?: () => void } | null; return: Fiber | null };
  let fiber = element.unstable_fiber as Fiber | null | undefined;
  while (fiber && typeof fiber.memoizedProps?.onPress !== 'function') fiber = fiber.return;
  if (!fiber?.memoizedProps?.onPress) throw new Error('no onPress');
  return fiber.memoizedProps.onPress;
}

/** Renders the list and waits for the catalogue, so the details screen finds the agent in the cache. */
async function openCatalogue() {
  const view = await render(withQueries(<DiscoverScreen />));
  expect(await screen.findByText('Elitea Travel Planner')).toBeTruthy();
  return view;
}

describe('My agents', () => {
  it('is read only when chosen, opens an agent of mine, and gives way to the Marketplace again', async () => {
    const server = install('1.3');
    server.on('GET', `/elitea_core/applications/prompt_lib/${P}`, {
      status: 200,
      body: { rows: [{ id: gid(5), name: 'Mine', authors: [{ id: gid(42) }] }, { id: gid(6), name: 'Theirs', authors: [{ id: gid(43) }] }] },
    });
    await openCatalogue();
    expect(server.requests.some((r) => r.url.pathname.includes('/applications/prompt_lib/'))).toBe(false);
    await fireEvent.press(screen.getByRole('radio', { name: 'My agents' }));
    await fireEvent.press(await screen.findByTestId(`my-agent-${gid(5)}`));
    expect(mockPush).toHaveBeenCalledWith({ pathname: '/my-agent/[id]', params: { id: gid(5) } });
    expect(screen.queryByText('Theirs')).toBeNull();
    await fireEvent.press(screen.getByRole('radio', { name: 'Marketplace' }));
    expect(await screen.findByText('Elitea Travel Planner')).toBeTruthy();
  });
});

describe('Discover is client contract 1.3', () => {
  // The tab is always there (discoverTab.test.tsx), so the screen does the gating.
  it('before the workspace is known the screen waits for it, without asking the server or saying "not available"', async () => {
    const server = install('1.3');
    __resetWorkspaceInfoForTests();
    await render(withQueries(<DiscoverScreen />));
    expect(screen.getByText('Checking this workspace')).toBeTruthy();
    expect(screen.queryByText("Marketplace isn't available")).toBeNull();
    expect(server.requests).toHaveLength(0);
    await act(async () => setWorkspaceInfo({ origin: FAKE_ORIGIN, discovery: DiscoveryDocumentSchema.parse(discoveryDocument13()) }));
    expect(await screen.findByText('Elitea Travel Planner')).toBeTruthy();
  });

});

describe('Discover list', () => {
  it('shows each public agent with its description, category, tags and icon (workspace origin only)', async () => {
    install('1.3');
    await openCatalogue();
    expect(screen.getByText('Elitea Concierge')).toBeTruthy();
    expect(screen.getByText('Elitea Concierge: a public agent anyone can find in Discover.')).toBeTruthy();
    // On its card, and as a filter chip (two categories in the catalogue).
    expect(screen.getAllByText('Project Management')).toHaveLength(2);
    expect(screen.getByText('#planning')).toBeTruthy();
    expect(screen.getByText('#travel')).toBeTruthy();
    expect(screen.getAllByText('Other')).toHaveLength(2);
    // The icon is downloaded through the origin guard with redirects refused and shown from its bytes.
    await waitFor(() => expect(screen.getAllByTestId('agent-icon-image')).toHaveLength(1));
    expect(screen.getByTestId('agent-icon-image').props.source).toEqual({ uri: PNG_DATA });
    expect(mockExpoFetch).toHaveBeenCalledTimes(1);
    const [url, init] = mockExpoFetch.mock.calls[0] as [string, RequestInit];
    expect(url).toBe(`${FAKE_ORIGIN}/icons/1/076958cfcd17545b.png`);
    expect(init.redirect).toBe('error');
    expect(new Headers(init.headers).get('Authorization')).toBeNull();
    expect(screen.getByText('EC')).toBeTruthy();
  });

  it('an icon path that redirects (or answers anything but a vetted image) shows the monogram; <Image> never gets a URL', async () => {
    install('1.3');
    mockExpoFetch.mockImplementation(async () => {
      throw new TypeError("Redirect is not allowed when redirect mode is 'error'");
    });
    await openCatalogue();
    await waitFor(() => expect(mockExpoFetch).toHaveBeenCalled());
    await act(async () => {});
    // AgentIcon is the only <Image> on the list: none is rendered, so none was given the URL.
    expect(screen.queryByTestId('agent-icon-image')).toBeNull();
    expect(screen.getByText('ET')).toBeTruthy();
  });

  it('has no search field of its own: the Search tab searches the agents, and this list asks for all of them', async () => {
    const server = install('1.3');
    await openCatalogue();
    expect(mockHeader.headerSearchBarOptions).toBeUndefined();
    expect(server.requests.some((r) => r.url.searchParams.has('query'))).toBe(false);
  });

  it('says so when nothing matches', async () => {
    const server = install('1.3');
    server.on('GET', LIST, { status: 200, body: { rows: [], total: 0 } });
    await render(withQueries(<DiscoverScreen />));
    expect(await screen.findByText('No public agents yet')).toBeTruthy();
  });

  it('a category chip narrows the cards to that category, and All brings them back', async () => {
    install('1.3');
    await openCatalogue();
    expect(screen.getByRole('tab', { name: 'All' }).props.accessibilityState).toMatchObject({ selected: true });
    await fireEvent.press(screen.getByRole('tab', { name: 'Other' }));
    expect(screen.queryByText('Elitea Travel Planner')).toBeNull();
    expect(screen.getByText('Elitea Concierge')).toBeTruthy();
    await fireEvent.press(screen.getByRole('tab', { name: 'All' }));
    expect(screen.getByText('Elitea Travel Planner')).toBeTruthy();
  });

  it('the bar button switches between the card grid and the list, and says what it will do', async () => {
    install('1.3');
    await openCatalogue();
    expect(screen.getByTestId('discover-grid')).toBeTruthy();
    expect(headerAction().label).toBe('Show as list');
    await act(async () => headerAction().onPress());
    expect(screen.getByTestId('discover-list')).toBeTruthy();
    expect(headerAction().label).toBe('Show as grid');
    expect(screen.getByRole('button', { name: /^Elitea Travel Planner, Project Management/ })).toBeTruthy();
  });

  it("the list keeps each agent's category and tags on the row, and in what VoiceOver reads (F5)", async () => {
    install('1.3');
    await openCatalogue();
    await act(async () => headerAction().onPress());
    const row = within(screen.getByTestId('discover-list'));
    expect(row.getByText('#planning')).toBeTruthy();
    expect(row.getByText('#travel')).toBeTruthy();
    // The category: once on the row, once as its filter chip above the list.
    expect(screen.getAllByText('Project Management')).toHaveLength(2);
    expect(screen.getByRole('button', { name: /^Elitea Travel Planner, Project Management, .*tags (travel, planning|planning, travel)$/ })).toBeTruthy();
  });

  it('a row opens the agent', async () => {
    install('1.3');
    await openCatalogue();
    await fireEvent.press(screen.getByTestId(`public-agent-${AGENT}`));
    expect(mockPush).toHaveBeenCalledWith({ pathname: '/discover/[id]', params: { id: AGENT } });
  });
});

describe('Agent details', () => {
  it('shows the agent, its welcome message and starters, and starts a chat in the active project', async () => {
    const server = install('1.3');
    const list = await openCatalogue();
    await list.unmount();
    mockParams = { id: AGENT };
    await render(withQueries(<PublicAgentScreen />));
    expect(screen.getByText('Elitea Travel Planner')).toBeTruthy();
    expect(screen.getByText('Agent · version v1')).toBeTruthy();
    expect(await screen.findByText('Welcome to Elitea Travel Planner!')).toBeTruthy();
    expect(screen.getByText('What can you do?')).toBeTruthy();
    expect(screen.getByText('The conversation is created in My project.')).toBeTruthy();
    await fireEvent.press(screen.getByRole('button', { name: 'Start a chat in My project' }));
    await waitFor(() => expect(mockReplace).toHaveBeenCalledWith({ pathname: '/c/[id]', params: { id: createdConversation.id } }));
    const writes = server.requests.filter((r) => r.method === 'POST');
    expect(writes.map((r) => r.url.pathname)).toEqual([`/api/v2${CREATE}`, `/api/v2${ADD}`]);
    expect(JSON.parse(writes[1].body!)[0]).toEqual({
      entity_name: 'application',
      entity_meta: { id: AGENT, project_id: OTHER_PROJECT, name: 'Elitea Travel Planner' },
      entity_settings: { version_id: VERSION },
    });
  });

  it('a starter opens the new chat with its text in the composer (handed over in memory, never sent)', async () => {
    install('1.3');
    const list = await openCatalogue();
    await list.unmount();
    mockParams = { id: AGENT };
    await render(withQueries(<PublicAgentScreen />));
    await fireEvent.press(await screen.findByTestId('starter-1'));
    await waitFor(() => expect(mockReplace).toHaveBeenCalled());
    const target = mockReplace.mock.calls[0][0] as { pathname: string; params: { id: string; intent: string } };
    expect(target.pathname).toBe('/c/[id]');
    expect(target.params.id).toBe(createdConversation.id);
    expect(readHandoff(target.params.intent)).toEqual({ agent: null, prefill: 'Give me three ideas' });
  });

  it('a second tap before the first one re-renders starts nothing (one conversation, not two)', async () => {
    const server = install('1.3');
    const list = await openCatalogue();
    await list.unmount();
    mockParams = { id: AGENT };
    await render(withQueries(<PublicAgentScreen />));
    const starter = await screen.findByTestId('starter-1');
    const button = screen.getByTestId('start-public-chat');
    // Three touches inside one frame (one act): the disabled state has not rendered yet.
    await act(async () => {
      pressHandlerOf(button)();
      pressHandlerOf(button)();
      pressHandlerOf(starter)();
    });
    await waitFor(() => expect(mockReplace).toHaveBeenCalled());
    expect(mockReplace).toHaveBeenCalledTimes(1);
    const creates = server.requests.filter((r) => r.method === 'POST' && r.url.pathname === `/api/v2${CREATE}`);
    expect(creates).toHaveLength(1);
  });
  it('a refused start says why and stays on the agent', async () => {
    const server = install('1.3');
    server.on('POST', CREATE, { status: 403, body: { error: 'forbidden' } });
    const list = await openCatalogue();
    await list.unmount();
    mockParams = { id: AGENT };
    await render(withQueries(<PublicAgentScreen />));
    await fireEvent.press(screen.getByTestId('start-public-chat'));
    expect(await screen.findByText("You can't start conversations in this project.")).toBeTruthy();
    expect(mockReplace).not.toHaveBeenCalled();
  });

  it('a start that may have left an empty conversation behind says so and refreshes the conversation list', async () => {
    const server = install('1.3');
    server.on('POST', ADD, 'network_error');
    server.on('DELETE', `/elitea_core/conversation/prompt_lib/${P}/`, 'network_error');
    const list = await openCatalogue();
    await list.unmount();
    mockParams = { id: AGENT };
    await render(withQueries(<PublicAgentScreen />));
    const invalidate = jest.spyOn(queries, 'invalidateQueries');
    await fireEvent.press(screen.getByTestId('start-public-chat'));
    expect(await screen.findByText("Couldn't start the conversation. An empty one may be left in your list.")).toBeTruthy();
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ['p', P, 'conversations'] });
    expect(mockReplace).not.toHaveBeenCalled();
  });

  it('works without details (getPublicApplication failing)', async () => {
    const server = install('1.3');
    server.on('GET', `/elitea_core/public_application/prompt_lib/${AGENT}/v1`, { status: 404, body: { error: 'application not found' } });
    const list = await openCatalogue();
    await list.unmount();
    mockParams = { id: AGENT };
    await render(withQueries(<PublicAgentScreen />));
    await waitFor(() => expect(server.requests.some((r) => r.url.pathname.includes('/public_application/'))).toBe(true));
    expect(screen.queryByText('Start with')).toBeNull();
    expect(screen.getByTestId('start-public-chat')).toBeTruthy();
  });

  it('follows the catalogue when it refetches underneath: a republished version is the one the chat pins', async () => {
    const server = install('1.3');
    server.on('GET', `/elitea_core/public_application/prompt_lib/${AGENT}/v2`, { status: 404, body: { error: 'application not found' } });
    const list = await openCatalogue();
    await list.unmount();
    mockParams = { id: AGENT };
    await render(withQueries(<PublicAgentScreen />));
    expect(screen.getByText('Agent · version v1')).toBeTruthy();
    // Settled: nothing else on the page re-renders it from here on.
    expect(await screen.findByText('Welcome to Elitea Travel Planner!')).toBeTruthy();
    // The list query refetched (app focus, reconnect) and the agent now has a new published version.
    await act(async () => {
      queries.setQueriesData<InfiniteData<PublicAgentPage, number>>({ queryKey: ['p', P, 'discover', 'list'] }, (data) =>
        data === undefined
          ? data
          : {
              ...data,
              pages: data.pages.map((page) => ({
                ...page,
                agents: page.agents.map((a) => (a.id === AGENT ? { ...a, versionId: OTHER_VERSION, versionName: 'v2' } : a)),
              })),
            },
      );
    });
    expect(await screen.findByText('Agent · version v2')).toBeTruthy();
    await fireEvent.press(screen.getByTestId('start-public-chat'));
    await waitFor(() => expect(mockReplace).toHaveBeenCalled());
    const add = server.requests.find((r) => r.method === 'POST' && r.url.pathname === `/api/v2${ADD}`);
    expect(JSON.parse(add!.body!)[0].entity_settings).toEqual({ version_id: OTHER_VERSION });
  });

  it('shows the agent once the catalogue arrives (opened before the list of this project was loaded)', async () => {
    install('1.3');
    mockParams = { id: AGENT };
    await render(withQueries(<PublicAgentScreen />));
    expect(screen.getByText('Agent not found')).toBeTruthy();
    await act(async () => {
      queries.setQueryData<InfiniteData<PublicAgentPage, number>>(['p', P, 'discover', 'list', ''], {
        pages: [publicAgentPageOf(publicList, 0)],
        pageParams: [0],
      });
    });
    expect(await screen.findByText('Elitea Travel Planner')).toBeTruthy();
    expect(screen.queryByText('Agent not found')).toBeNull();
  });

  it('an agent not in the loaded catalogue reads as not found', async () => {
    install('1.3');
    mockParams = { id: gid(77) };
    await render(withQueries(<PublicAgentScreen />));
    expect(screen.getByText('Agent not found')).toBeTruthy();
    await fireEvent.press(screen.getByText('Back to Marketplace'));
    expect(mockBack).toHaveBeenCalled();
  });
});

it('monograms', () => {
  expect(monogramOf('Elitea Travel Planner')).toBe('ET');
  expect(monogramOf('  solo ')).toBe('S');
  expect(monogramOf('')).toBe('?');
});
