/** Issue 4094: the people invited to a new chat are in its Participants list before the first message. */
import type { ReactElement } from 'react';

import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider, createMemoryHistory, createRootRoute, createRouter } from '@tanstack/react-router';
import { render, screen } from '@testing-library/react';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';

import { ChatParticipantsPanel } from './ChatParticipantsPanel';
import { withInvitedPeople } from './invitedPeople';

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
const INVITED = [{ id: '00000007-0000-4000-8001-000000000000', name: 'Ada Lovelace' }];

beforeEach(() => { configureGeneratedClient({ baseUrl: '/api/v2' }); });
afterEach(() => { resetGeneratedClient(); });

it('lists an invited person in a new chat, with no way to remove a row the server does not have', async () => {
  const handlers = { onSelectParticipant: vi.fn(), onDeleteParticipant: vi.fn(), onEditParticipant: vi.fn(), onAddParticipants: undefined };
  const Root = (): ReactElement => (
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <ChatParticipantsPanel activeConversation={{ isNew: true }} invitedPeople={INVITED} activeParticipant={undefined} projectId={'00000005-0000-4000-8001-000000000000'} isMcpVisible={false} handlers={handlers} />
      </ThemeProvider>
    </QueryClientProvider>
  );
  const router = createRouter({ routeTree: createRootRoute({ component: Root }), history: createMemoryHistory({ initialEntries: ['/'] }), context: { auth: { getSelectedProjectId: () => '5' } } });
  render(<RouterProvider router={router} />);
  expect(await screen.findByRole('button', { name: 'Mention Ada Lovelace' })).toBeInTheDocument();
  expect(screen.queryByRole('button', { name: /remove|delete/i })).toBeNull();
});

it('leaves a saved conversation as the server has it', () => {
  const saved = { id: '1', uuid: 'u', name: 'Saved', participants: [] };
  expect(withInvitedPeople(saved, INVITED)).toBe(saved);
});
