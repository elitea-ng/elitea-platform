import type { ReactElement } from 'react';

import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider, createMemoryHistory, createRootRoute, createRouter } from '@tanstack/react-router';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { SocketClientContext } from '@/shared/api/socket/client';
import { createTestSocketClient } from '@/shared/api/socket/testing';
import { installTestEventSource, type TestEventSourceRegistry } from '@/shared/api/sse/testing';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { resetConfigForTests } from '@/shared/config/get-config';
import { server } from '@/test/setup';

import ChatBox from './ChatBox';

const INTEGRATION_TIMEOUT_MS = 20_000;
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
const UUID = '00000000-0000-4000-8000-000000001626';
const EVENTS_URL = '/api/v2/executions/2/exec-1626/events';
const RESPONSE_ID = '00000000-0000-4000-8000-0000000016a1';
const GENERATION = '00000000-0000-4000-8000-0000000016b1';

const USER = { id: '900', entity_name: 'user', entity_meta: { id: 6 }, meta: { user_name: 'Reader' } };
const AGENT = {
  id: '901',
  entity_name: 'application',
  entity_meta: { id: 143, project_id: '2', name: 'Classic Agent' },
  entity_settings: { version_id: '164', agent_type: 'agent' },
};
const PIPELINE = {
  id: '902',
  entity_name: 'application',
  entity_meta: { id: 144, project_id: '2', name: 'ETL Pipeline' },
  entity_settings: { version_id: '165', agent_type: 'pipeline' },
};

let registry: TestEventSourceRegistry;
let startBodies: Record<string, unknown>[];
let scrollIntoView: PropertyDescriptor | undefined;

beforeEach(() => {
  registry = installTestEventSource();
  startBodies = [];
  vi.stubGlobal('elitea_ui_config', { vite_server_url: '/api/v2', vite_base_uri: '/', vite_public_project_id: 'public' });
  scrollIntoView = Object.getOwnPropertyDescriptor(Element.prototype, 'scrollIntoView');
  Object.defineProperty(Element.prototype, 'scrollIntoView', { configurable: true, writable: true, value: vi.fn() });
  resetConfigForTests();
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    http.get('*/elitea_core/application/prompt_lib/2/:id', ({ params }) => {
      const isPipeline = params['id'] === '144';
      const versionId = isPipeline ? '165' : '164';
      return HttpResponse.json({
        id: Number(params['id']),
        name: isPipeline ? 'ETL Pipeline' : 'Classic Agent',
        versions: [{ id: versionId, name: 'base' }],
        version_details: {
          id: versionId,
          agent_type: isPipeline ? 'pipeline' : 'agent',
          meta: { internal_tools: [] },
          tools: [],
        },
      });
    }),
    http.post(`*/elitea_core/messages/prompt_lib/2/${UUID}`, async ({ request }) => {
      startBodies.push((await request.json()) as Record<string, unknown>);
      return HttpResponse.json({
        execution_id: 'exec-1626',
        response_message_id: RESPONSE_ID,
        execution_generation: GENERATION,
        events_url: EVENTS_URL,
      });
    }),
    http.get('*/configurations/models/2', () =>
      HttpResponse.json({ items: [{ name: 'fixture-model', project_id: '2', default: true }], default_model_name: 'fixture-model' }),
    ),
    http.get('*/elitea_core/index_types/prompt_lib/2', () =>
      HttpResponse.json({ items: [], total: 0, document_types: { pdf: 'application/pdf' } }),
    ),
    http.get('*/configurations/tts_voices/*', () => HttpResponse.json({ items: [] })),
    http.get('*/elitea_core/message_traces/prompt_lib/2/:id', () =>
      HttpResponse.json({ rows: [], limit: 50, offset: 0, has_more: false }),
    ),
    http.get('*/elitea_core/message_feedback/prompt_lib/2/:id', () => HttpResponse.json({ likes: 0, dislikes: 0 })),
  );
});

afterEach(() => {
  if (scrollIntoView === undefined) Reflect.deleteProperty(Element.prototype, 'scrollIntoView');
  else Object.defineProperty(Element.prototype, 'scrollIntoView', scrollIntoView);
  registry.restore();
  vi.unstubAllGlobals();
  resetConfigForTests();
  resetGeneratedClient();
});

function renderChat(participant: Record<string, unknown>) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 }, mutations: { retry: false } } });
  const socketClient = createTestSocketClient();
  const conversation = { id: 1626, uuid: UUID, name: 'Test chat', participants: [USER, participant], message_groups: [] };
  function Root(): ReactElement {
    return (
      <QueryClientProvider client={queryClient}>
        <SocketClientContext.Provider value={socketClient}>
          <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
            <ChatBox projectId="2" conversation={{ active: conversation }} user={{ id: '6', name: 'Reader', avatar: '' }} />
          </ThemeProvider>
        </SocketClientContext.Provider>
      </QueryClientProvider>
    );
  }
  const router = createRouter({
    routeTree: createRootRoute({ component: Root }),
    history: createMemoryHistory({ initialEntries: ['/'] }),
    context: { auth: { getSelectedProjectId: () => '2' } },
  });
  return render(<RouterProvider router={router} />);
}

it('hides Run to completion and omits unattended for a pipeline target across reload, while offering it for an agent', async () => {
  const user = userEvent.setup();
  const pipelineView = renderChat(PIPELINE);

  const input = await screen.findByTestId('chat-message-input');
  expect(screen.queryByTestId('chat-run-to-completion-open')).not.toBeInTheDocument();

  await user.click(input);
  await user.keyboard('run pipeline');
  await waitFor(() => expect(screen.getByTestId('chat-send-button')).toBeEnabled());
  await user.keyboard('{Enter}');
  await waitFor(() => expect(startBodies).toHaveLength(1));
  expect(startBodies[0]).toMatchObject({ participant_id: 902 });
  expect(Object.hasOwn(startBodies[0] ?? {}, 'unattended')).toBe(false);

  // Unmount and remount (simulating page reload): control stays hidden and unattended stays omitted.
  pipelineView.unmount();
  const reloadedView = renderChat(PIPELINE);
  await screen.findByTestId('chat-message-input');
  expect(screen.queryByTestId('chat-run-to-completion-open')).not.toBeInTheDocument();
  reloadedView.unmount();

  // Classic agent target offers "Run to completion" on by default and sends the unattended grant.
  startBodies = [];
  renderChat(AGENT);
  const toggle = await screen.findByTestId('chat-run-to-completion-toggle');
  expect(toggle).toHaveAttribute('aria-pressed', 'true');

  const agentInput = await screen.findByTestId('chat-message-input');
  await user.click(agentInput);
  await user.keyboard('run agent');
  await waitFor(() => expect(screen.getByTestId('chat-send-button')).toBeEnabled());
  await user.keyboard('{Enter}');
  await waitFor(() => expect(startBodies).toHaveLength(1));
  expect(startBodies[0]).toMatchObject({
    participant_id: 901,
    unattended: { continue_step_limit: true, continue_output_limit: true, goal_check: true },
  });
}, INTEGRATION_TIMEOUT_MS);
