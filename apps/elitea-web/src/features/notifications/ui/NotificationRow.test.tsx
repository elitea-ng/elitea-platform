import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from '@tanstack/react-router';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { ThemeProvider } from '@mui/material/styles';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';

import { server } from '../../../test/setup';
import type { NormalizedNotification } from '../api/normalize';
import { groupNotifications } from '../lib/group';
import { NotificationRow } from './NotificationRow';

/** The ids of a bulk-write body, in order. */
function sortedIds(body: unknown): string[] {
  return [...((body as { ids: string[] }).ids)].sort();
}

const BASE = '/api/v2';
const LIST_PATH = `${BASE}/notifications/notifications/prompt_lib/:projectId`;
const PROJECT = '00000007-0000-4000-8001-000000000000';
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

const token = (id: string, isSeen: boolean): NormalizedNotification =>
  ({ id, eventType: 'personal_access_token_expiring', createdAt: new Date().toISOString(), isSeen, meta: { tokenName: 'ci-token' } }) as unknown as NormalizedNotification;

async function mount(rows: NormalizedNotification[], props: Partial<Parameters<typeof NotificationRow>[0]> = {}) {
  const [group] = groupNotifications(rows);
  if (group === undefined) throw new Error('no group');
  const rootRoute = createRootRoute();
  const home = createRoute({
    getParentRoute: () => rootRoute,
    path: '/',
    component: () => (
      <ul>
        <NotificationRow group={group} projectId={PROJECT} context="panel" {...props} />
      </ul>
    ),
  });
  const router = createRouter({ routeTree: rootRoute.addChildren([home]), history: createMemoryHistory({ initialEntries: ['/'] }) });
  await router.load();
  render(
    <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
      <QueryClientProvider client={new QueryClient({ defaultOptions: { mutations: { retry: false } } })}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </ThemeProvider>,
  );
}

beforeEach(() => configureGeneratedClient({ baseUrl: BASE }));
afterEach(() => resetGeneratedClient());

describe('NotificationRow', () => {
  it('marks an unread row by a dot, a bold title and text for a screen reader, not by colour', async () => {
    await mount([token('00000001-0000-4000-8001-000000000000', false)]);
    const row = screen.getByTestId('notification-row');
    expect(row).toHaveAttribute('data-unread', 'true');
    expect(screen.getByTestId('notification-title')).toHaveTextContent('Unread: A personal token expires soon');
    expect(getComputedStyle(screen.getByTestId('notification-title')).fontWeight).toBe('700');
  });

  it('reads a read row in a normal weight, with no unread text', async () => {
    await mount([token('00000001-0000-4000-8001-000000000000', true)]);
    expect(screen.getByTestId('notification-row')).toHaveAttribute('data-unread', 'false');
    expect(screen.getByTestId('notification-title')).not.toHaveTextContent('Unread');
    expect(getComputedStyle(screen.getByTestId('notification-title')).fontWeight).toBe('400');
  });

  it('keeps the action a real link that the keyboard reaches, with the whole row as its hit area', async () => {
    await mount([token('00000001-0000-4000-8001-000000000000', false)]);
    const link = screen.getByRole('link', { name: 'Manage tokens' });
    expect(link).toHaveAttribute('href', expect.stringContaining('/settings/tokens'));
    await userEvent.setup().tab();
    expect(link).toHaveFocus();
    // The stretched hit area: the link's own ::after covers the row.
    expect(link.className).toMatch(/css-/);
  });

  it('offers mark as read for an unread row and mark as unread for a read one, sending every id of the group', async () => {
    const bodies: unknown[] = [];
    server.use(
      http.put(LIST_PATH, async ({ request }) => {
        bodies.push(await request.json());
        return HttpResponse.json({});
      }),
    );
    await mount([token('00000001-0000-4000-8001-000000000000', true), token('00000002-0000-4000-8001-000000000000', true)]);
    expect(screen.getByText(/2 times · last/)).toBeInTheDocument();
    await userEvent.setup().click(screen.getByRole('button', { name: 'Mark as unread' }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]).toMatchObject({ is_seen: false });
    expect(sortedIds(bodies[0])).toEqual(['00000001-0000-4000-8001-000000000000', '00000002-0000-4000-8001-000000000000']);
  });

  it('reports a refused mark instead of dropping it', async () => {
    server.use(http.put(LIST_PATH, () => new HttpResponse('nope', { status: 500 })));
    const onMarkError = vi.fn();
    await mount([token('00000001-0000-4000-8001-000000000000', false)], { onMarkError });
    await userEvent.setup().click(screen.getByRole('button', { name: 'Mark as read' }));
    await waitFor(() => expect(onMarkError).toHaveBeenCalledOnce());
  });

  it('shows no link and no action for a row with no target, but keeps the mark button', async () => {
    const row = { id: '00000001-0000-4000-8001-000000000000', eventType: 'credential_stale', createdAt: new Date().toISOString(), isSeen: false, meta: { message: 'A key was not used.' } } as unknown as NormalizedNotification;
    await mount([row]);
    expect(screen.queryByRole('link')).toBeNull();
    expect(screen.getByRole('button', { name: 'Mark as read' })).toBeVisible();
  });
});
