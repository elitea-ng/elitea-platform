/**
 * Issue 3551: "Chat with agent" opens a chat with NO active participant. The send
 * and "To:" resolve to the conversation's only agent, but the greeting read the
 * active participant's details, so the welcome message and the starters never
 * showed. The greeting now follows the resolved target, like the attachments gate.
 */
import type { ReactElement } from 'react';

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider, createMemoryHistory, createRootRoute, createRouter } from '@tanstack/react-router';
import { render, screen, waitFor } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { useChatBoxParticipant, type UseChatBoxParticipantParams } from './useChatBoxParticipant';

const STARTERS = ['Say hello', 'Tell me a fact', 'Give me a tip', 'Summarise yourself'];
const AGENT = { id: '00000041-0000-4000-8001-000000000000', entity_name: 'application', entity_meta: { id: '00000285-0000-4000-8001-000000000000', project_id: '00000002-0000-4000-8001-000000000000' }, entity_settings: { version_id: '00000164-0000-4000-8001-000000000000' } };

function Probe(props: UseChatBoxParticipantParams): ReactElement {
  const { welcomeMessage, participantStarters } = useChatBoxParticipant(props);
  return (
    <output data-testid="greeting" data-starters={(participantStarters ?? []).join('|')}>
      {welcomeMessage ?? ''}
    </output>
  );
}

function renderProbe(props: UseChatBoxParticipantParams): void {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  const router = createRouter({
    routeTree: createRootRoute({ component: () => <QueryClientProvider client={queryClient}><Probe {...props} /></QueryClientProvider> }),
    history: createMemoryHistory({ initialEntries: ['/'] }),
    context: { auth: { getSelectedProjectId: () => '00000002-0000-4000-8001-000000000000' } },
  });
  render(<RouterProvider router={router} />);
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    http.get('*/elitea_core/application/prompt_lib/00000002-0000-4000-8001-000000000000/00000285-0000-4000-8001-000000000000', () =>
      HttpResponse.json({
        id: '00000285-0000-4000-8001-000000000000',
        name: 'Greeter',
        versions: [{ id: '00000164-0000-4000-8001-000000000000', name: 'base' }],
        version_details: { id: '00000164-0000-4000-8001-000000000000', welcome_message: 'Hi from the greeter', conversation_starters: STARTERS, meta: {} },
      }),
    ),
  );
});
afterEach(() => resetGeneratedClient());

it('shows the resolved agent greeting when nothing is picked as active (issue 3551)', async () => {
  renderProbe({ activeParticipant: undefined, conversationParticipants: [AGENT], target: { participant: AGENT, participantId: '00000041-0000-4000-8001-000000000000' }, isAgentsPage: false });
  await waitFor(() => expect(screen.getByTestId('greeting')).toHaveTextContent('Hi from the greeter'));
  expect(screen.getByTestId('greeting')).toHaveAttribute('data-starters', STARTERS.join('|'));
});

it('keeps reading the editor participant on the agent editor surface', async () => {
  renderProbe({ activeParticipant: AGENT, conversationParticipants: [AGENT], target: { participant: AGENT, participantId: '00000041-0000-4000-8001-000000000000' }, isAgentsPage: true });
  await waitFor(() => expect(screen.getByTestId('greeting')).toHaveTextContent('Hi from the greeter'));
});

it('shows no greeting for a plain-model chat', async () => {
  renderProbe({ activeParticipant: undefined, conversationParticipants: [], target: { participant: undefined, participantId: undefined }, isAgentsPage: false });
  await new Promise((resolve) => { setTimeout(resolve, 50); });
  expect(screen.getByTestId('greeting')).toHaveTextContent('');
  expect(screen.getByTestId('greeting')).toHaveAttribute('data-starters', '');
});
