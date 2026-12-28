/**
 * The conversations under the sidebar's Chats row: Pinned first, then the
 * date buckets with their disclosure captions (Pinned and Today open, older
 * groups closed with a count, each remembered; the group that holds the open
 * conversation opens for it), the open conversation highlighted (also after
 * the list is read again), Local work threads left out, Archive asks first
 * and takes the row away (and keeps it away when the list mounts again), Fork
 * opens the new chat, a folder delete the server refuses is told in a toast,
 * and the trailing "Archived" row opens the archived chats page.
 */
import { useState } from 'react';

import { createMemoryHistory, createRootRoute, createRoute, createRouter, Outlet, RouterProvider, useLocation } from '@tanstack/react-router';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { AppProviders } from '@/app/providers/AppProviders';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { installTestEventSource } from '@/shared/api/sse/testing';
import { resetConversationActivityOverlay } from '@/shared/lib/conversationActivity';
import { resetConfigForTests } from '@/shared/config/get-config';
import { clearNamespace } from '@/shared/lib/storage';
import { server } from '@/test/setup';

import { ChatsSection } from '../ui/ChatsSection';

const globals = globalThis as unknown as Record<string, unknown>;
const at = new Date().toISOString();
const row = (id: string, name: string, extra: Record<string, unknown> = {}) => ({ id: /^\d+$/.test(id) ? `${id.padStart(8, '0')}-0000-4000-8001-000000000000` : id, name, author_id: '00000003-0000-4000-8001-000000000000', updated_at: at, created_at: at, ...extra });

const LISTING = {
  pinned: { conversations: [row('81', 'Release checklist')] },
  folders: [],
  date_groups: [
    { name: 'Today', total: 2, offset: 2, conversations: [row('00000072-0000-4000-8001-000000000000', 'quick overview'), row('73', 'local thread', { source: 'local_work' })] },
    { name: 'Yesterday', total: 1, offset: 1, conversations: [row('00000075-0000-4000-8001-000000000000', 'Postgres connection math')] },
    { name: 'This week', total: 1, offset: 1, conversations: [row('00000077-0000-4000-8001-000000000000', 'Helm values')] },
  ],
  total_folders: 0,
};

function Section({ canArchive = true, canDeleteFolder = false }: { readonly canArchive?: boolean; readonly canDeleteFolder?: boolean }): React.JSX.Element {
  const location = useLocation();
  // A remount of the list over the same query cache (the sidebar collapsed and opened again).
  const [shown, setShown] = useState(true);
  return (
    <>
      <button type="button" onClick={() => setShown((current) => !current)}>
        toggle list
      </button>
      {shown && <ChatsSection projectId={'00000042-0000-4000-8001-000000000000'} pathname={location.pathname} canArchive={canArchive} canDeleteFolder={canDeleteFolder} />}
      <p data-testid="where">{location.pathname}</p>
      <Outlet />
    </>
  );
}

function mount(path = '/chat/00000072-0000-4000-8001-000000000000', canArchive = true, canDeleteFolder = false) {
  const rootRoute = createRootRoute({ component: () => <Section canArchive={canArchive} canDeleteFolder={canDeleteFolder} /> });
  const page = () => null;
  const router = createRouter({
    routeTree: rootRoute.addChildren([
      createRoute({ getParentRoute: () => rootRoute, path: '/chat', component: page }),
      createRoute({ getParentRoute: () => rootRoute, path: '/chat/archived', component: page }),
      createRoute({ getParentRoute: () => rootRoute, path: '/chat/$conversationId', component: page }),
      createRoute({ getParentRoute: () => rootRoute, path: '/$projectId/chat/$conversationId', component: page }),
    ]),
    history: createMemoryHistory({ initialEntries: [path] }),
  });
  render(
    <AppProviders>
      <RouterProvider router={router} />
    </AppProviders>,
  );
  return router;
}

let archived: string[];
let forked: { readonly id: string; readonly body: unknown }[];

beforeEach(() => {
  resetConfigForTests();
  globals['elitea_ui_config'] = { vite_server_url: 'https://elitea.example', vite_base_uri: '/', vite_public_project_id: '00000001-0000-4000-8001-000000000000' };
  configureGeneratedClient({ baseUrl: '/api/v2' });
  clearNamespace();
  archived = [];
  listingReads = 0;
  forked = [];
  server.use(
    http.get('*/auth/permissions/prompt_lib/:projectId', () => HttpResponse.json([{ name: 'models.chat.folders.get', enabled: true }])),
    http.get('*/social/author', () => HttpResponse.json({ id: '00000003-0000-4000-8001-000000000000', name: 'Me' })),
    // The server leaves an archived conversation out of the listing.
    http.get('*/elitea_core/folder/prompt_lib/:projectId', () => {
      listingReads += 1;
      return HttpResponse.json({
        ...LISTING,
        date_groups: LISTING.date_groups.map((group) => ({ ...group, conversations: group.conversations.filter((item) => !archived.includes(String(item.id))) })),
      });
    }),
    http.put('*/elitea_core/conversation_archive/prompt_lib/:projectId/:conversationId', ({ params }) => {
      archived.push(String(params['conversationId']));
      return HttpResponse.json({ ok: true });
    }),
    http.get('*/elitea_core/conversations/prompt_lib/:projectId', () => HttpResponse.json({ rows: [], total: 0 })),
    http.post('*/elitea_core/conversation_fork/prompt_lib/:projectId/:conversationId', async ({ params, request }) => {
      forked.push({ id: String(params['conversationId']), body: await request.json().catch(() => null) });
      return HttpResponse.json({ id: '00000090-0000-4000-8001-000000000000', name: 'Helm values (fork)', source: 'elitea', created_at: at, updated_at: at, duration: -1, message_groups_count: 2, is_pinned: false, is_archived: false, forked_from: { conversation_id: '00000077-0000-4000-8001-000000000000' } }, { status: 201 });
    }),
  );
});

afterEach(() => {
  resetConversationActivityOverlay();
  resetGeneratedClient();
  resetConfigForTests();
  delete globals['elitea_ui_config'];
});

let listingReads: number;

const labels = (): string[] =>
  screen.getAllByTestId(/^shell-(chats-group|conversation)$/).map((node) => node.querySelector('.shell-group-caption')?.textContent ?? node.textContent ?? '');
// The group's disclosure button (the row's test id is on its frame, the button inside it).
const caption = (name: string): HTMLElement =>
  within(screen.getAllByTestId('shell-chats-group').find((node) => node.querySelector('.shell-group-caption')?.textContent === name) as HTMLElement).getByRole('button');

describe('ChatsSection', () => {
  it('lists Pinned first, then the date buckets with native captions, and leaves Local work threads out', async () => {
    mount();
    await screen.findByText('quick overview');
    // Pinned and Today are open; Yesterday and Previous 7 days are closed and show their counts.
    expect(labels()).toEqual(['Pinned', 'Release checklist', 'Today', 'quick overview', 'Yesterday', 'Previous 7 days']);
    expect(caption('Yesterday')).toHaveAttribute('aria-expanded', 'false');
    expect(within(caption('Yesterday')).getByTestId('shell-chats-group-count')).toHaveTextContent('1');
    expect(caption('Today')).toHaveAttribute('aria-expanded', 'true');
    expect(screen.queryByText('local thread')).not.toBeInTheDocument();
  });

  it('lists a pinned folder before the others and marks it, and marks a pinned conversation (issue 2031)', async () => {
    server.use(
      http.get('*/elitea_core/folder/prompt_lib/:projectId', () =>
        HttpResponse.json({
          ...LISTING,
          folders: [
            { id: 'f1', name: 'Alpha', conversations: [] },
            { id: 'f2', name: 'Beta', conversations: [], meta: { is_pinned: true } },
          ],
          total_folders: 2,
        }),
      ),
    );
    mount();
    await screen.findByText('quick overview');
    const folders = screen.getAllByTestId('shell-chats-folder');
    expect(folders.map((node) => node.textContent)).toEqual([expect.stringContaining('Beta'), expect.stringContaining('Alpha')]);
    expect(within(folders[0] as HTMLElement).getByTestId('shell-pin-mark')).toBeInTheDocument();
    expect(within(folders[1] as HTMLElement).queryByTestId('shell-pin-mark')).not.toBeInTheDocument();
    const pinnedRow = screen.getByText('Release checklist').closest('[data-testid="shell-conversation"]') as HTMLElement;
    expect(within(pinnedRow).getByTestId('shell-pin-mark')).toBeInTheDocument();
  });

  it('opens and closes a group from its caption, and remembers it when the list mounts again', async () => {
    const user = userEvent.setup();
    mount('/chat');
    await screen.findByText('quick overview');
    await user.click(caption('Yesterday'));
    expect(await screen.findByText('Postgres connection math')).toBeInTheDocument();
    await user.click(caption('Today'));
    expect(screen.queryByText('quick overview')).not.toBeInTheDocument();
    expect(JSON.parse(window.localStorage.getItem('el.desktop.chatGroupsOpen') ?? '{}')).toEqual({ yesterday: true, today: false });

    await user.click(screen.getByRole('button', { name: 'toggle list' }));
    await user.click(screen.getByRole('button', { name: 'toggle list' }));
    expect(await screen.findByText('Postgres connection math')).toBeInTheDocument();
    expect(screen.queryByText('quick overview')).not.toBeInTheDocument();
  });

  it('opens a closed group that holds the open conversation, keeps it selected after the list is read again, and lets the person close the group', async () => {
    const user = userEvent.setup();
    mount('/chat/00000077-0000-4000-8001-000000000000');
    const open = await screen.findByText('Helm values');
    expect(open.closest('button')).toHaveAttribute('aria-current', 'page');
    expect(caption('Previous 7 days')).toHaveAttribute('aria-expanded', 'true');
    // Opened for the conversation, not remembered.
    expect(window.localStorage.getItem('el.desktop.chatGroupsOpen')).toBeNull();

    // An archive of another row reads the listing again: the open row is still the selected one.
    const reads = listingReads;
    const other = screen.getAllByTestId('shell-conversation').find((node) => node.textContent?.includes('quick overview'));
    await user.click(within(other as HTMLElement).getByTestId('shell-conversation-more'));
    await user.click(await screen.findByRole('menuitem', { name: 'Archive' }));
    await user.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Archive' }));
    await waitFor(() => expect(listingReads).toBeGreaterThan(reads));
    await waitFor(() => expect(screen.queryByText('quick overview')).not.toBeInTheDocument());
    expect((await screen.findByText('Helm values')).closest('button')).toHaveAttribute('aria-current', 'page');

    await user.click(caption('Previous 7 days'));
    expect(screen.queryByText('Helm values')).not.toBeInTheDocument();
  });

  it('highlights the open conversation and opens another on click', async () => {
    const user = userEvent.setup();
    const router = mount('/chat/00000072-0000-4000-8001-000000000000');
    const open = await screen.findByText('quick overview');
    expect(open.closest('button')).toHaveAttribute('aria-current', 'page');
    await user.click(caption('Previous 7 days'));
    expect(screen.getByText('Helm values').closest('button')).not.toHaveAttribute('aria-current');
    await user.click(screen.getByText('Helm values'));
    await waitFor(() => expect(router.state.location.pathname).toBe('/00000042-0000-4000-8001-000000000000/chat/00000077-0000-4000-8001-000000000000'));
  });

  it('archives from the ⋯ menu after a confirmation, and the row leaves the list', async () => {
    const user = userEvent.setup();
    mount();
    await screen.findByText('quick overview');
    await user.click(caption('Yesterday'));
    await screen.findByText('Postgres connection math');
    const target = screen.getAllByTestId('shell-conversation').find((node) => node.textContent?.includes('Postgres'));
    await user.click(within(target as HTMLElement).getByTestId('shell-conversation-more'));
    await user.click(await screen.findByRole('menuitem', { name: 'Archive' }));
    const dialog = await screen.findByRole('dialog');
    expect(dialog).toHaveTextContent('everyone in the project');
    await user.click(within(dialog).getByRole('button', { name: 'Archive' }));
    await waitFor(() => expect(screen.queryByText('Postgres connection math')).not.toBeInTheDocument());
    expect(archived).toEqual(['00000075-0000-4000-8001-000000000000']);
  });

  it('tells the person when a folder cannot be deleted, and keeps the folder (issue 3702)', async () => {
    server.use(
      http.get('*/elitea_core/folder/prompt_lib/:projectId', () =>
        HttpResponse.json({ ...LISTING, folders: [{ id: 'f1', name: 'Alpha', owner_id: '00000003-0000-4000-8001-000000000000', conversations: [row('79', 'In a folder', { folder_id: '00000001-0000-4000-8001-000000000000' })], total: 1, offset: 1 }], total_folders: 1 }),
      ),
      http.delete('*/elitea_core/folder/prompt_lib/:projectId/:folderId', () => HttpResponse.json({ error: 'the folder could not be deleted' }, { status: 409 })),
    );
    const user = userEvent.setup();
    mount('/chat/00000072-0000-4000-8001-000000000000', true, true);
    const folder = await screen.findByTestId('shell-chats-folder');
    await user.click(within(folder).getByTestId('shell-chats-folder-more'));
    await user.click(await screen.findByRole('menuitem', { name: 'Delete…' }));
    const dialog = await screen.findByRole('dialog');
    await user.click(within(dialog).getByRole('button', { name: 'Delete' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('the folder could not be deleted');
    expect(screen.getByTestId('shell-chats-folder')).toHaveTextContent('Alpha');
  });

  it('disables Archive without the archive right (the server would answer 403)', async () => {
    const user = userEvent.setup();
    mount('/chat/00000072-0000-4000-8001-000000000000', false);
    await screen.findByText('quick overview');
    await user.click(caption('Yesterday'));
    await screen.findByText('Postgres connection math');
    const target = screen.getAllByTestId('shell-conversation').find((node) => node.textContent?.includes('Postgres'));
    await user.click(within(target as HTMLElement).getByTestId('shell-conversation-more'));
    expect(await screen.findByRole('menuitem', { name: 'Archive' })).toHaveAttribute('aria-disabled', 'true');
  });

  it('keeps an archived row out of the list when the list mounts again over the same cache', async () => {
    const user = userEvent.setup();
    mount();
    await screen.findByText('quick overview');
    await user.click(caption('Yesterday'));
    await screen.findByText('Postgres connection math');
    const target = screen.getAllByTestId('shell-conversation').find((node) => node.textContent?.includes('Postgres'));
    await user.click(within(target as HTMLElement).getByTestId('shell-conversation-more'));
    await user.click(await screen.findByRole('menuitem', { name: 'Archive' }));
    await user.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Archive' }));
    await waitFor(() => expect(screen.queryByText('Postgres connection math')).not.toBeInTheDocument());
    expect(archived).toEqual(['00000075-0000-4000-8001-000000000000']);

    await user.click(screen.getByRole('button', { name: 'toggle list' }));
    expect(screen.queryByTestId('shell-chats')).not.toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'toggle list' }));
    await screen.findByText('quick overview');
    expect(screen.queryByText('Postgres connection math')).not.toBeInTheDocument();
  });

  it('forks the whole chat from the ⋯ menu and opens the new chat', async () => {
    const user = userEvent.setup();
    const router = mount();
    await screen.findByText('quick overview');
    await user.click(caption('Previous 7 days'));
    await screen.findByText('Helm values');
    const target = screen.getAllByTestId('shell-conversation').find((node) => node.textContent?.includes('Helm'));
    await user.click(within(target as HTMLElement).getByTestId('shell-conversation-more'));
    await user.click(await screen.findByRole('menuitem', { name: 'Fork' }));
    await waitFor(() => expect(router.state.location.pathname).toBe('/00000042-0000-4000-8001-000000000000/chat/00000090-0000-4000-8001-000000000000'));
    expect(forked).toEqual([{ id: '00000077-0000-4000-8001-000000000000', body: {} }]);
  });

  const quickOverview = (): HTMLElement => screen.getAllByTestId('shell-conversation').find((node) => node.textContent?.includes('quick overview')) as HTMLElement;

  it('offers no Save as team… without the teams create right (issue 1620)', async () => {
    const user = userEvent.setup();
    mount();
    await screen.findByText('quick overview');
    await user.click(within(quickOverview()).getByTestId('shell-conversation-more'));
    await screen.findByRole('menuitem', { name: 'Fork' });
    expect(screen.queryByRole('menuitem', { name: 'Save as team…' })).not.toBeInTheDocument();
  });

  it('saves a chat as a team from the ⋯ menu with the teams create right (issue 1620)', async () => {
    const user = userEvent.setup();
    let saved: { readonly id: string; readonly body: unknown } | undefined;
    server.use(
      http.get('*/auth/permissions/prompt_lib/:projectId', () =>
        HttpResponse.json([{ name: 'models.chat.folders.get', enabled: true }, { name: 'models.teams.create', enabled: true }])),
      http.post('*/elitea_core/agent_team_from_conversation/prompt_lib/:projectId/:conversationId', async ({ params, request }) => {
        saved = { id: String(params['conversationId']), body: await request.json() };
        return HttpResponse.json({ id: '00000003-0000-4000-8001-000000000000', project_id: '00000042-0000-4000-8001-000000000000', name: 'Crew', description: '', floor_policy: 'addressed', lead_position: 0, members: [] }, { status: 201 });
      }),
    );
    mount();
    await screen.findByText('quick overview');
    await user.click(within(quickOverview()).getByTestId('shell-conversation-more'));
    await user.click(await screen.findByRole('menuitem', { name: 'Save as team…' }));
    const name = await screen.findByTestId('agent-team-save-as-name');
    expect(name).toHaveValue('quick overview');
    await user.clear(name);
    await user.type(name, 'Crew');
    await user.click(screen.getByRole('button', { name: 'Save' }));
    await waitFor(() => expect(saved).toEqual({ id: '00000072-0000-4000-8001-000000000000', body: { name: 'Crew', description: '' } }));
  });

  it('opens the archived chats page from the trailing Archived row, and marks it there', async () => {
    const user = userEvent.setup();
    const router = mount('/chat');
    await user.click(within(await screen.findByTestId('shell-chats-archived')).getByRole('button'));
    await waitFor(() => expect(router.state.location.pathname).toBe('/chat/archived'));
    expect(within(screen.getByTestId('shell-chats-archived')).getByRole('button')).toHaveAttribute('aria-current', 'page');
    await screen.findByText('quick overview');
    expect(screen.getByText('quick overview').closest('button')).not.toHaveAttribute('aria-current');
  });

  it('shows the activity of each row, counts what needs the person, and follows the live frames (client contract 1.12)', async () => {
    const registry = installTestEventSource();
    try {
      const now = new Date().toISOString();
      const later = new Date(Date.now() + 5_000).toISOString();
      const act = (state: string, unread: boolean) => ({ activity: { state, since: now }, last_activity_at: now, unread });
      server.use(
        http.get('*/elitea_core/folder/prompt_lib/:projectId', () =>
          HttpResponse.json({
            pinned: { conversations: [row('81', 'Release checklist', act('idle', false))], needs_you: 0 },
            folders: [],
            date_groups: [
              { name: 'Today', total: 2, offset: 2, needs_you: 1, conversations: [row('00000072-0000-4000-8001-000000000000', 'quick overview', act('running', false)), row('74', 'waiting on me', act('needs_you', true))] },
              { name: 'Yesterday', total: 1, offset: 1, needs_you: 0, conversations: [row('00000075-0000-4000-8001-000000000000', 'Postgres connection math', act('idle', true))] },
            ],
            total_folders: 0,
          }),
        ),
      );
      const user = userEvent.setup();
      mount('/chat');
      await screen.findByText('quick overview');
      // Yesterday starts closed; open it to see its row.
      await user.click(caption('Yesterday'));
      const glyphOf = (name: string) => within(screen.getByText(name).closest('[data-testid="shell-conversation"]') as HTMLElement).queryByTestId('conversation-activity-glyph');
      expect(glyphOf('quick overview')).toHaveAttribute('data-kind', 'running');
      expect(glyphOf('waiting on me')).toHaveAttribute('data-kind', 'needs_you');
      expect(glyphOf('Postgres connection math')).toHaveAttribute('data-kind', 'unread');
      expect(screen.getByText('Postgres connection math')).toHaveAttribute('data-unread', 'true');
      expect(glyphOf('Release checklist')).toHaveAttribute('data-kind', 'done');
      expect(screen.getByText('Release checklist')).not.toHaveAttribute('data-unread');
      expect(screen.getAllByTestId('activity-needs-you').map((node) => node.textContent)).toEqual(['1 needs you']);

      // The turn finishes while the person looks at the list: the row turns unread, without a refetch.
      await waitFor(() => expect(registry.getOpen().some((source) => source.url === 'https://elitea.example/events/prompt_lib/00000042-0000-4000-8001-000000000000')).toBe(true));
      registry.emit('conversation_activity', JSON.stringify({ conversation_id: '00000072-0000-4000-8001-000000000000', state: 'idle', since: later, last_activity_at: later, unread_hint: true }));
      await waitFor(() => expect(glyphOf('quick overview')).toHaveAttribute('data-kind', 'unread'));
      expect(screen.getByText('quick overview')).toHaveAttribute('data-unread', 'true');
      // Another turn pauses: the group counts it at once.
      registry.emit('conversation_activity', JSON.stringify({ conversation_id: '00000075-0000-4000-8001-000000000000', state: 'needs_you', since: later, last_activity_at: later, unread_hint: true }));
      await waitFor(() => expect(screen.getAllByTestId('activity-needs-you').map((node) => node.textContent)).toEqual(['1 needs you', '1 needs you']));
      // The person read it on another device.
      registry.emit('conversation_activity', JSON.stringify({ conversation_id: '00000072-0000-4000-8001-000000000000', unread_hint: false, read_at: new Date(Date.now() + 10_000).toISOString() }));
      await waitFor(() => expect(glyphOf('quick overview')).toHaveAttribute('data-kind', 'done'));
    } finally {
      registry.restore();
    }
  });
});

/**
 * Issue 3915: a group's "N needs you" finds those chats. One among the rows
 * the list holds opens; more than one filters the group to them.
 */
describe('ChatsSection — "N needs you" finds the chats (issue 3915)', () => {
  const now = new Date().toISOString();
  const waiting = { activity: { state: 'needs_you', since: now }, last_activity_at: now, unread: true };
  const idle = { activity: { state: 'idle', since: now }, last_activity_at: now, unread: false };
  const listing = (today: readonly ReturnType<typeof row>[], yesterday: readonly ReturnType<typeof row>[]) =>
    http.get('*/elitea_core/folder/prompt_lib/:projectId', () =>
      HttpResponse.json({
        pinned: { conversations: [], needs_you: 0 },
        folders: [],
        date_groups: [
          { name: 'Today', total: today.length, offset: today.length, conversations: today },
          { name: 'Yesterday', total: yesterday.length, offset: yesterday.length, conversations: yesterday },
        ],
        total_folders: 0,
      }),
    );

  it('opens the one chat that needs the person, from a closed group', async () => {
    server.use(listing([row('00000072-0000-4000-8001-000000000000', 'quick overview', idle)], [row('00000075-0000-4000-8001-000000000000', 'waiting on me', waiting), row('76', 'old notes', idle)]));
    const user = userEvent.setup();
    const router = mount('/chat');
    const button = await screen.findByRole('button', { name: '1 needs you' });
    await user.click(button);
    await waitFor(() => expect(router.state.location.pathname).toBe('/00000042-0000-4000-8001-000000000000/chat/00000075-0000-4000-8001-000000000000'));
  });

  it('loads the next page instead of showing an empty filter when none of the waiting chats is loaded yet', async () => {
    const pages: string[] = [];
    server.use(
      http.get('*/elitea_core/folder/prompt_lib/:projectId', ({ request }) => {
        const url = new URL(request.url);
        if (url.searchParams.has('date_group')) {
          pages.push(url.searchParams.get('date_group') ?? '');
          return HttpResponse.json({ conversations: [row('00000077-0000-4000-8001-000000000000', 'paged-in wait', waiting)], total: 3 });
        }
        return HttpResponse.json({
          pinned: { conversations: [], needs_you: 0 },
          folders: [],
          date_groups: [{ name: 'Today', total: 3, offset: 2, needs_you: 1, conversations: [row('00000072-0000-4000-8001-000000000000', 'first idle', idle), row('73', 'second idle', idle)] }],
          total_folders: 0,
        });
      }),
    );
    const user = userEvent.setup();
    mount('/chat');
    await screen.findByText('second idle');
    await user.click(screen.getByRole('button', { name: '1 needs you' }));
    await waitFor(() => expect(pages).toEqual(['Today']));
    expect(screen.queryByTestId('shell-chats-show-all')).toBeNull();
    expect(screen.getByText('first idle')).toBeInTheDocument();
    expect(await screen.findByText('paged-in wait')).toBeInTheDocument();
  });

  it('shows only the chats that need the person, and all of them again on "Show all chats"', async () => {
    server.use(listing([row('00000072-0000-4000-8001-000000000000', 'first wait', waiting), row('73', 'just chatting', idle), row('74', 'second wait', waiting)], []));
    const user = userEvent.setup();
    const router = mount('/chat');
    await screen.findByText('just chatting');

    const button = screen.getByRole('button', { name: '2 needs you' });
    await user.click(button);
    expect(button).toHaveAttribute('aria-pressed', 'true');
    expect(screen.queryByText('just chatting')).toBeNull();
    expect(screen.getByText('first wait')).toBeInTheDocument();
    expect(screen.getByText('second wait')).toBeInTheDocument();
    // The group header's own button is untouched: the group stays open and nothing navigates.
    expect(router.state.location.pathname).toBe('/chat');

    await user.click(within(screen.getByTestId('shell-chats-show-all')).getByRole('button'));
    expect(await screen.findByText('just chatting')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: '2 needs you' })).toHaveAttribute('aria-pressed', 'false');
  });
});

/**
 * Issue 3965: a folder's "N needs you" is a control that finds its chats, as a
 * date group's does. It sits beside the folder's button, outside the part of
 * the row that gives way to the hover menu.
 */
describe('ChatsSection — a folder\'s "N needs you" (issue 3965)', () => {
  const now = new Date().toISOString();
  const waiting = { activity: { state: 'needs_you', since: now }, last_activity_at: now, unread: true };
  const idle = { activity: { state: 'idle', since: now }, last_activity_at: now, unread: false };
  const folderListing = (conversations: readonly ReturnType<typeof row>[]) =>
    http.get('*/elitea_core/folder/prompt_lib/:projectId', () =>
      HttpResponse.json({
        pinned: { conversations: [], needs_you: 0 },
        folders: [{ id: 'f1', name: 'Alpha', owner_id: '00000003-0000-4000-8001-000000000000', conversations, total: conversations.length, offset: conversations.length }],
        date_groups: [],
        total_folders: 1,
      }),
    );

  it('is a button of its own, outside the folder button and outside the part the hover menu replaces', async () => {
    server.use(folderListing([row('90', 'first wait', waiting), row('91', 'just chatting', idle), row('92', 'second wait', waiting)]));
    mount('/chat');
    const control = await screen.findByRole('button', { name: '2 needs you' });
    const folder = screen.getByTestId('shell-chats-folder');
    expect(folder).toContainElement(control);
    // Not a button inside a button, and not in the meta part that the hover menu hides.
    expect(control.parentElement?.closest('button')).toBeNull();
    expect(control.closest('.shell-row-meta')).toBeNull();
    expect(control.closest('.shell-row-action')).not.toBeNull();
    // The folder's own menu is still there.
    expect(within(folder).getByTestId('shell-chats-folder-more')).toBeInTheDocument();
  });

  it('opens the closed folder and shows only the chats that need the person, then all of them again, from the keyboard', async () => {
    server.use(folderListing([row('90', 'first wait', waiting), row('91', 'just chatting', idle), row('92', 'second wait', waiting)]));
    const user = userEvent.setup();
    const router = mount('/chat');
    const control = await screen.findByRole('button', { name: '2 needs you' });
    expect(screen.queryByText('just chatting')).toBeNull();

    control.focus();
    await user.keyboard('{Enter}');
    expect(control).toHaveAttribute('aria-pressed', 'true');
    expect(screen.getByText('first wait')).toBeInTheDocument();
    expect(screen.getByText('second wait')).toBeInTheDocument();
    expect(screen.queryByText('just chatting')).toBeNull();
    // Nothing navigates: the folder's own button is untouched.
    expect(router.state.location.pathname).toBe('/chat');

    await user.click(within(screen.getByTestId('shell-chats-show-all')).getByRole('button'));
    expect(await screen.findByText('just chatting')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: '2 needs you' })).toHaveAttribute('aria-pressed', 'false');
  });

  it('opens the one chat that needs the person', async () => {
    server.use(folderListing([row('90', 'first wait', waiting), row('91', 'just chatting', idle)]));
    const user = userEvent.setup();
    const router = mount('/chat');
    await user.click(await screen.findByRole('button', { name: '1 needs you' }));
    await waitFor(() => expect(router.state.location.pathname).toBe('/00000042-0000-4000-8001-000000000000/chat/00000090-0000-4000-8001-000000000000'));
  });

  it('draws no control for a folder with nothing waiting', async () => {
    server.use(folderListing([row('91', 'just chatting', idle)]));
    mount('/chat');
    await screen.findByTestId('shell-chats-folder');
    expect(screen.queryByRole('button', { name: /needs you/ })).toBeNull();
  });
});
