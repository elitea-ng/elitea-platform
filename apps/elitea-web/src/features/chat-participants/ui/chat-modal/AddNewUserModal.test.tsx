/**
 * The Add Participants picker: "Whole team" (issue 3909) and the people already invited shown checked (issue 3910).
 *
 * Only the network is substituted (MSW): the member list, the author and the router context are the real hooks.
 */
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider, createMemoryHistory, createRootRoute, createRouter } from '@tanstack/react-router';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { getUserListMockHandler } from '@/shared/api/generated/admin/admin.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { getGetCurrentAuthorMockHandler } from '@/shared/api/generated/social/social.msw';
import { server } from '@/test/setup';

import AddNewUserModal from './AddNewUserModal';

const BASE = '/api/v2';
const MEMBERS = [
  { id: '1', name: 'Me', email: 'me@example.test', roles: [] },
  { id: '2', name: 'Ada', email: 'ada@example.test', roles: [] },
  { id: '3', name: 'Bo', email: 'bo@example.test', roles: [] },
  { id: '4', name: 'Cy', email: 'cy@example.test', roles: [] },
];

type Props = Parameters<typeof AddNewUserModal>[0];

function renderModal(props: Partial<Props> = {}): { onAddUsers: ReturnType<typeof vi.fn> } {
  const onAddUsers = vi.fn();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  const rootRoute = createRootRoute({
    component: () => (
      <QueryClientProvider client={client}>
        <AddNewUserModal open onClose={vi.fn()} onAddUsers={onAddUsers} {...props} />
      </QueryClientProvider>
    ),
  });
  const router = createRouter({
    routeTree: rootRoute,
    history: createMemoryHistory({ initialEntries: ['/'] }),
    context: { auth: { getSelectedProjectId: () => 'team-9' } },
  });
  render(<RouterProvider router={router} />);
  return { onAddUsers };
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
  server.use(
    getGetCurrentAuthorMockHandler({ id: '1', name: 'Me', email: 'me@example.test', avatar: '', description: '', personal_project_id: 'personal-1' }),
    getUserListMockHandler({ rows: MEMBERS, total: MEMBERS.length }),
  );
});

afterEach(() => {
  resetGeneratedClient();
});

function sentIds(onAddUsers: ReturnType<typeof vi.fn>): string[] {
  const users = onAddUsers.mock.calls[0]?.[0] as { id: string }[] | undefined;
  return (users ?? []).map((user) => String(user.id));
}

describe('AddNewUserModal', () => {
  it('offers "Whole team" with the teammates it would add, leaving out the signed-in person and people already in the chat', async () => {
    renderModal({ participants: [{ entity_name: 'user', entity_meta: { id: '4' } }] });
    const row = await screen.findByTestId('add-participant-whole-team');
    await waitFor(() => expect(row).toHaveTextContent('Whole team (2)'));
  });

  it('selects every teammate at once and adds them once, as a snapshot (issue 3909)', async () => {
    const user = userEvent.setup();
    const { onAddUsers } = renderModal();
    await waitFor(() => expect(screen.getByTestId('add-participant-whole-team')).toHaveTextContent('Whole team (3)'));

    await user.click(screen.getByTestId('add-participant-whole-team'));
    await user.click(screen.getByTestId('add-participants-confirm'));
    expect(onAddUsers).toHaveBeenCalledTimes(1);
    expect(sentIds(onAddUsers)).toEqual(['2', '3', '4']);
  });

  it('unselects the whole team when clicked again', async () => {
    const user = userEvent.setup();
    renderModal();
    const row = await screen.findByTestId('add-participant-whole-team');
    await waitFor(() => expect(row).toHaveTextContent('Whole team (3)'));
    await user.click(row);
    expect(screen.getByTestId('add-participants-confirm')).toBeEnabled();
    await user.click(row);
    expect(screen.getByTestId('add-participants-confirm')).toBeDisabled();
  });

  it('hides "Whole team" while searching', async () => {
    const user = userEvent.setup();
    renderModal();
    await screen.findByTestId('add-participant-whole-team');
    await user.type(screen.getByTestId('add-participants-search'), 'Ada');
    await waitFor(() => expect(screen.queryByTestId('add-participant-whole-team')).not.toBeInTheDocument());
  });

  it('shows the people already invited as checked, and answers the whole set without the ones unchecked (issue 3910)', async () => {
    const user = userEvent.setup();
    const { onAddUsers } = renderModal({ initialSelected: [{ id: '2', name: 'Ada' }, { id: '3', name: 'Bo' }] });
    const ada = await screen.findByTestId('add-participant-option-2');
    expect(within(ada).getByTestId('CheckCircleRoundedIcon')).toBeInTheDocument();
    expect(screen.getByTestId('add-participants-confirm')).toHaveTextContent('Save');

    await user.click(ada);
    await user.click(screen.getByTestId('add-participant-option-4'));
    await user.click(screen.getByTestId('add-participants-confirm'));
    expect(sentIds(onAddUsers)).toEqual(['3', '4']);
  });

  it('lets the person uncheck everyone already invited and save that', async () => {
    const user = userEvent.setup();
    const { onAddUsers } = renderModal({ initialSelected: [{ id: '2', name: 'Ada' }] });
    await user.click(await screen.findByTestId('add-participant-option-2'));
    const confirm = screen.getByTestId('add-participants-confirm');
    expect(confirm).toBeEnabled();
    await user.click(confirm);
    expect(onAddUsers).toHaveBeenCalledWith([]);
  });

  it('shows an invited person the member list no longer holds, checked, so they can be unchecked (issue 3910)', async () => {
    const user = userEvent.setup();
    const { onAddUsers } = renderModal({ initialSelected: [{ id: '9', name: 'Gone' }] });
    const row = await screen.findByTestId('add-participant-option-9');
    expect(row).toHaveTextContent('Gone');
    expect(within(row).getByTestId('CheckCircleRoundedIcon')).toBeInTheDocument();
    await user.click(row);
    await user.click(screen.getByTestId('add-participants-confirm'));
    expect(onAddUsers).toHaveBeenCalledWith([]);
  });

  describe('a project with more people than the list shows (issue 4456)', () => {
    const TEAM = [...MEMBERS, ...Array.from({ length: 146 }, (_, i) => ({ id: String(i + 5), name: i === 145 ? '' : `Member ${i + 5}`, email: `member${i + 5}@example.test`, roles: [] }))];

    beforeEach(() => {
      server.use(
        http.get(`${BASE}/console/users/default/:projectId`, ({ request }) => {
          const params = new URL(request.url).searchParams;
          const found = TEAM.filter((member) => member.email.includes(params.get('search') ?? ''));
          const offset = Number(params.get('offset') ?? 0);
          return HttpResponse.json({ rows: found.slice(offset, offset + Number(params.get('limit') ?? 20)), total: found.length });
        }),
      );
    });

    it('says there are more people, and "Whole team" adds all of them but the signed-in person and those in the chat', async () => {
      const user = userEvent.setup();
      const { onAddUsers } = renderModal({ participants: [{ entity_name: 'user', entity_meta: { id: '120' } }] });
      expect(await screen.findByTestId('add-participants-more')).toBeInTheDocument();
      const row = screen.getByTestId('add-participant-whole-team');
      expect(row).toHaveTextContent(/^Whole team$/);

      await user.click(row);
      await waitFor(() => expect(row).toHaveTextContent('Whole team (148)'));
      await user.click(screen.getByTestId('add-participants-confirm'));
      const ids = sentIds(onAddUsers);
      expect(ids).toHaveLength(148);
      expect(ids).toContain('150');
      expect(ids).not.toContain('1');
      expect(ids).not.toContain('120');
    });

    it('says so when the whole team cannot be read, and selects nobody', async () => {
      const user = userEvent.setup();
      renderModal();
      await screen.findByTestId('add-participants-more');
      server.use(http.get(`${BASE}/console/users/default/:projectId`, () => HttpResponse.json({ error: 'no' }, { status: 500 })));
      await user.click(screen.getByTestId('add-participant-whole-team'));
      await waitFor(() => expect(screen.getByTestId('add-participant-whole-team')).toHaveTextContent('could not be read'));
      expect(screen.getByTestId('add-participants-confirm')).toBeDisabled();
    });

    it('finds a person who is not on the page, and shows the e-mail address of one without a name', async () => {
      const user = userEvent.setup();
      const { onAddUsers } = renderModal();
      await screen.findByTestId('add-participants-more');
      await user.type(screen.getByTestId('add-participants-search'), 'member150@');
      await user.click(await screen.findByTestId('add-participant-option-150'));
      expect(screen.getAllByText(/member150@example\.test/).length).toBeGreaterThan(1);
      expect(screen.queryByText(/• (User|Unknown)/)).not.toBeInTheDocument();
      await user.click(screen.getByTestId('add-participants-confirm'));
      expect(sentIds(onAddUsers)).toEqual(['150']);
    });
  });
});
