/**
 * Issue 4458, on the real route tree with the real shell: what each form of a
 * chat's address does. Only the chat page itself is a stand-in, which says
 * the project and the chat it was given and reads the chat as the page does.
 */
import { useEffect } from 'react';

import { createMemoryHistory, createRouter, RouterProvider, useParams } from '@tanstack/react-router';
import { QueryClientProvider, type QueryClient } from '@tanstack/react-query';
import { ThemeProvider } from '@mui/material/styles';
import { act, render, screen, waitFor } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { createAppQueryClient } from '@/app/providers/queryClient';
import type { RouterContext } from '@/app/router-context';
import { conversationApi } from '@/entities/conversation';
import { ChatAddressGate } from '@/processes/chat/ui/ChatAddressGate';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { resetConfigForTests } from '@/shared/config/get-config';
import { readPersistedProject, writePersistedProject } from '@/shared/lib/selectedProjectPersistence';
import { server } from '@/test/setup';
import { useSelectedProjectStore } from '@/widgets/app-shell';

import { routeTree } from '../../routeTree.gen';
import { Route as ChatLayout } from '../_shell/_chat';

const pageMounts = { count: 0 };

function PageStandIn() {
  const { conversationId } = useParams({ strict: false }) as { conversationId?: string };
  const projectId = useSelectedProjectStore((state) => state.project?.id);
  const details = conversationApi.useDetails({ projectId: projectId ?? '', id: conversationId ?? '' }, { enabled: projectId !== undefined && conversationId !== undefined });
  useEffect(() => {
    pageMounts.count += 1;
  }, []);
  return <p data-testid="page">{`${projectId ?? '-'}|${conversationId ?? 'new'}|${details.data?.name ?? '-'}`}</p>;
}

// The layout as `_chat.tsx` renders it (`routeWiring.test.ts` holds that), with the stand-in for the page.
ChatLayout.update({
  component: () => (
    <ChatAddressGate>
      <PageStandIn />
    </ChatAddressGate>
  ),
});

/** Chat number 7 exists in both projects. The first GUID starts with 3. */
const P3 = '00000003-0000-4000-8001-000000000000';
const P5 = '00000005-0000-4000-8001-000000000000';
const IN_THREE = '3f2a6c1e-0d4b-4e55-9a77-1b2c3d4e5f60';
const IN_FIVE = '5b1d7a90-6c2f-4f11-8d3e-0a9b8c7d6e5f';
const CHATS = [
  { project: P3, id: '00000007-0000-4000-8001-000000000000', uuid: IN_THREE, name: 'Plan of three' },
  { project: P5, id: '00000007-0000-4000-8001-000000000000', uuid: IN_FIVE, name: 'Plan of five' },
];

const globals = globalThis as unknown as Record<string, unknown>;
let queryClient: QueryClient;
let detailReads: string[];
let projects: { id: string; name: string; suspended: boolean }[];

beforeEach(() => {
  resetConfigForTests();
  globals['elitea_ui_config'] = { vite_server_url: 'https://elitea.example', vite_base_uri: '/', vite_public_project_id: '00000001-0000-4000-8001-000000000000' };
  configureGeneratedClient({ baseUrl: '/api/v2' });
  queryClient = createAppQueryClient();
  pageMounts.count = 0;
  detailReads = [];
  projects = [
    { id: P3, name: 'Three', suspended: false },
    { id: P5, name: 'Five', suspended: false },
  ];
  server.use(
    http.get('*/projects/project/*', () => HttpResponse.json(projects)),
    http.get('*/social/author/*', () => HttpResponse.json({ id: '00000001-0000-4000-8001-000000000000', name: 'Ana', personal_project_id: '00000005-0000-4000-8001-000000000000' })),
    http.get('*/elitea_core/conversation/prompt_lib/:projectId/:id', ({ params }) => {
      detailReads.push(`${String(params['projectId'])}/${String(params['id'])}`);
      const row = CHATS.find((chat) => chat.project === params['projectId'] && (chat.uuid === String(params['id']).toLowerCase() || String(chat.id) === params['id']));
      return row === undefined ? HttpResponse.json({ error: 'not found' }, { status: 404 }) : HttpResponse.json(row);
    }),
  );
});

afterEach(() => {
  queryClient.clear();
  resetGeneratedClient();
  resetConfigForTests();
  delete globals['elitea_ui_config'];
  useSelectedProjectStore.setState({ project: null });
  localStorage.clear();
  sessionStorage.clear();
});

function open(path: string, selected = P5) {
  writePersistedProject({ id: selected, name: selected === P5 ? 'Five' : 'Three' });
  const history = createMemoryHistory({ initialEntries: ['/onboarding', path], initialIndex: 1 });
  const router = createRouter({
    routeTree,
    history,
    context: {
      auth: {
        getUser: () => ({ id: '00000001-0000-4000-8001-000000000000', personal_project_id: '00000005-0000-4000-8001-000000000000', permissions: ['models.chat.folders.get'], permissionsProjectId: selected }),
        getSelectedProjectId: () => readPersistedProject()?.id,
      },
    } satisfies RouterContext,
  });
  render(
    <QueryClientProvider client={queryClient}>
      <ThemeProvider theme={buildEliteaTheme(DEFAULT_BRAND_PACK)} defaultMode={DEFAULT_COLOR_SCHEME}>
        <RouterProvider router={router} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
  return { router, history };
}

const shown = (text: string) => waitFor(() => expect(screen.getByTestId('page')).toHaveTextContent(text), { timeout: 5000 });

describe('the full address', () => {
  it('opens the chat of the selected project and stays as it is', async () => {
    const { router } = open(`/${P5}/chat/${IN_FIVE}`);
    await shown(`${P5}|${IN_FIVE}|Plan of five`);
    expect(router.state.location.pathname).toBe(`/${P5}/chat/${IN_FIVE}`);
    expect(detailReads).toEqual([`${P5}/${IN_FIVE}`]);
  });

  it('selects the project it names when another one is selected', async () => {
    const { router } = open(`/${P3}/chat/${IN_THREE}`);
    await shown(`${P3}|${IN_THREE}|Plan of three`);
    expect(router.state.location.pathname).toBe(`/${P3}/chat/${IN_THREE}`);
    expect(readPersistedProject()).toEqual({ id: P3, name: 'Three' });
    expect(detailReads).toEqual([`${P3}/${IN_THREE}`]);
  });

  it('says there is no access to a project that is not the caller\'s, and asks nothing of it', async () => {
    projects = [{ id: P5, name: 'Five', suspended: false }];
    open(`/${P3}/chat/${IN_THREE}`);
    expect(await screen.findByTestId('chat-address-no-project', {}, { timeout: 5000 })).toHaveTextContent('You do not have access to this project');
    expect(detailReads).toEqual([]);
    expect(readPersistedProject()?.id).toBe(P5);
  });

  it('finds a project the caller joined after the list was read', async () => {
    projects = [{ id: P5, name: 'Five', suspended: false }];
    let reads = 0;
    server.use(
      http.get('*/projects/project/*', () => {
        reads += 1;
        return HttpResponse.json(reads === 1 ? projects : [...projects, { id: P3, name: 'Three', suspended: false }]);
      }),
    );
    open(`/${P3}/chat/${IN_THREE}`);
    await shown(`${P3}|${IN_THREE}|Plan of three`);
  });

  it('offers another try, and claims nothing, when the project list cannot be read', async () => {
    server.use(http.get('*/projects/project/*', () => HttpResponse.json({ error: 'refused' }, { status: 400 })));
    open(`/${P3}/chat/${IN_THREE}`);
    expect(await screen.findByTestId('chat-address-failed', {}, { timeout: 5000 })).toBeVisible();
    expect(screen.queryByTestId('chat-address-no-project')).toBeNull();
  });

  it('says the chat is not available when the project has no such chat', async () => {
    open(`/${P5}/chat/${IN_THREE}`);
    expect(await screen.findByTestId('chat-address-no-chat', {}, { timeout: 5000 })).toHaveTextContent('This chat is not available');
  });
});

describe('older addresses', () => {
  it.each([
    ['a GUID without a project', `/chat/${IN_FIVE}`, P5, IN_FIVE],
    ['a GUID in upper case', `/${P5}/chat/${IN_FIVE.toUpperCase()}`, P5, IN_FIVE],
  ])('%s becomes the full address', async (_what, path, project, guid) => {
    const { router, history } = open(`${path}?message_id=m1&name=Plan#end`);
    await waitFor(() => expect(router.state.location.pathname).toBe(`/${project}/chat/${guid}`), { timeout: 5000 });
    await shown(`${project}|${guid}|Plan of`);
    expect(router.state.location.search).toMatchObject({ message_id: 'm1', name: 'Plan' });
    expect(router.state.location.hash).toBe('end');
    // Replaced, not added: Back leaves the chat.
    expect(history.length).toBe(2);
    act(() => history.back());
    await waitFor(() => expect(router.state.location.pathname).toBe('/onboarding'));
  });

  it('keeps the page mounted, with its running answer, while a GUID gets its project', async () => {
    const { router } = open(`/chat/${IN_FIVE}`);
    await waitFor(() => expect(router.state.location.pathname).toBe(`/${P5}/chat/${IN_FIVE}`), { timeout: 5000 });
    await shown(`${P5}|${IN_FIVE}|Plan of five`);
    expect(pageMounts.count).toBe(1);
  });

  it('keeps the page mounted when a new chat gets its address', async () => {
    const { router } = open('/chat');
    await shown(`${P5}|new|-`);
    await act(() => router.navigate({ to: '/$projectId/chat/$conversationId', params: { projectId: '00000005-0000-4000-8001-000000000000', conversationId: IN_FIVE } }));
    await shown(`${P5}|${IN_FIVE}|Plan of five`);
    expect(pageMounts.count).toBe(1);
  });

  it('the query form of older links opens the chat it names', async () => {
    const { router, history } = open(`/chat?conversation=${IN_FIVE}&message_id=m1`);
    await waitFor(() => expect(router.state.location.pathname).toBe(`/${P5}/chat/${IN_FIVE}`), { timeout: 5000 });
    expect(router.state.location.search).toMatchObject({ message_id: 'm1' });
    expect((router.state.location.search as { conversation?: string }).conversation).toBeUndefined();
    expect(history.length).toBe(2);
  });
});

describe('what is not an address', () => {
  it.each([
    ['a project that only starts with a number', `/3f2a/chat/${IN_THREE}`],
    // `/${P3}/chat/7abc` is `/3/…` of any page: the project is selected, and this address is what is left.
    ['a chat that only starts with a number', '/chat/7abc'],
    ['a part of a GUID', '/chat/3f2a6c1e'],
    ['an old number of a chat', '/chat/7'],
    ['an old number of a project and a chat', '/3/chat/7'],
  ])('%s is not found', async (_what, path) => {
    open(path, P3);
    expect(await screen.findByTestId('not-found-page', {}, { timeout: 5000 })).toBeVisible();
    expect(detailReads).toEqual([]);
  });

  it('the archive is still the archive', () => {
    const { router } = open('/chat/archived');
    expect(router.matchRoutes('/chat/archived', {}).at(-1)?.routeId).toBe('/_shell/chat_/archived');
  });
});

describe('the person selects another project while a chat is open', () => {
  it('opens a new chat there: the address does not put the old project back', async () => {
    const { router } = open(`/${P5}/chat/${IN_FIVE}`);
    await shown(`${P5}|${IN_FIVE}|Plan of five`);
    act(() => {
      writePersistedProject({ id: P3, name: 'Three' });
      useSelectedProjectStore.setState({ project: { id: P3, name: 'Three' } });
    });
    await waitFor(() => expect(router.state.location.pathname).toBe('/chat'));
    await shown(`${P3}|new|-`);
    // Back opens the chat again, in its project.
    act(() => router.history.back());
    await shown(`${P5}|${IN_FIVE}|Plan of five`);
    expect(readPersistedProject()?.id).toBe(P5);
  });
});
