/**
 * #3544 in the composed chat: a stored answer of a pipeline that waits at its
 * `hitl` node. Above the composer the chat says the pipeline is paused; the
 * run details open, and their Stop ends the run
 * (`DELETE /elitea_core/task/prompt_lib/{project}/{response}`, which Main
 * accepts for a parked run: `agent_cancel.sql`, case "paused hitl root" of
 * `current_agent_cancel_postgres_integration_test.go`). After the stop the
 * pause card, the status and Stop go away without a reload.
 */
import type { ReactElement } from 'react';

import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider, createMemoryHistory, createRootRoute, createRouter } from '@tanstack/react-router';
import { render, screen, waitFor, within } from '@testing-library/react';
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
import { INTEGRATION_TIMEOUT_MS } from '@/test/timeouts';

import ChatBox from './ChatBox';

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
const UUID = '00000000-0000-4000-8000-000000003544';
const RESPONSE_ID = '00000000-0000-4000-8000-0000000035a1';

const USER = { id: '00000900-0000-4000-8001-000000000000', entity_name: 'user', entity_meta: { id: '00000006-0000-4000-8001-000000000000' }, meta: { user_name: 'Reader' } };
const PIPELINE = {
  id: '00000902-0000-4000-8001-000000000000',
  entity_name: 'application',
  entity_meta: { id: '00000144-0000-4000-8001-000000000000', project_id: '00000002-0000-4000-8001-000000000000', name: 'QA5-pj4-hitl' },
  entity_settings: { version_id: '00000165-0000-4000-8001-000000000000', agent_type: 'pipeline' },
};

const CARD = {
  type: 'hitl',
  interrupt_id: 'int-3544',
  guardrail_type: 'pipeline_hitl',
  node_name: 'Review',
  message: 'Review: Refund order 2001 for 12 EUR',
  available_actions: ['approve', 'edit', 'reject'],
  routes: { approve: 'Approved', edit: 'Edited', reject: 'Rejected' },
};

const MESSAGE_GROUPS = [
  { id: '00000001-0000-4000-8001-000000000000', uuid: '00000000-0000-4000-8000-0000000035a0', role: 'user', content: 'Refund order 2001 for 12 EUR', created_at: '2026-12-10T10:00:00Z', author_participant_id: '00000900-0000-4000-8001-000000000000', meta: {} },
  {
    id: '00000002-0000-4000-8001-000000000000',
    uuid: RESPONSE_ID,
    role: 'assistant',
    reply_to_id: '00000001-0000-4000-8001-000000000000',
    content: '',
    is_streaming: false,
    created_at: '2026-12-10T10:00:01Z',
    author_participant_id: '00000902-0000-4000-8001-000000000000',
    meta: { thread_id: 'thread-3544', hitl_interrupt: CARD, hitl_interrupts: [CARD] },
  },
];

let registry: TestEventSourceRegistry;
let stops: string[];
let scrollIntoView: PropertyDescriptor | undefined;

beforeEach(() => {
  registry = installTestEventSource();
  stops = [];
  vi.stubGlobal('elitea_ui_config', { vite_server_url: '/api/v2', vite_base_uri: '/', vite_public_project_id: 'public' });
  scrollIntoView = Object.getOwnPropertyDescriptor(Element.prototype, 'scrollIntoView');
  Object.defineProperty(Element.prototype, 'scrollIntoView', { configurable: true, writable: true, value: vi.fn() });
  resetConfigForTests();
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    http.get('*/elitea_core/application/prompt_lib/00000002-0000-4000-8001-000000000000/00000144-0000-4000-8001-000000000000', () =>
      HttpResponse.json({ id: '00000144-0000-4000-8001-000000000000', name: 'QA5-pj4-hitl', versions: [{ id: '165', name: 'base' }], version_details: { id: '165', agent_type: 'pipeline', meta: { internal_tools: [] }, tools: [] } }),
    ),
    http.delete('*/elitea_core/task/prompt_lib/00000002-0000-4000-8001-000000000000/:id', ({ params }) => {
      stops.push(String(params['id']));
      return new HttpResponse(null, { status: 204 });
    }),
    http.get('*/configurations/models/00000002-0000-4000-8001-000000000000', () => HttpResponse.json({ items: [{ name: 'fixture-model', project_id: '00000002-0000-4000-8001-000000000000', default: true }], default_model_name: 'fixture-model' })),
    http.get('*/elitea_core/index_types/prompt_lib/00000002-0000-4000-8001-000000000000', () => HttpResponse.json({ items: [], total: 0, document_types: {} })),
    http.get('*/configurations/tts_voices/*', () => HttpResponse.json({ items: [] })),
    http.get('*/elitea_core/message_traces/prompt_lib/00000002-0000-4000-8001-000000000000/:id', () => HttpResponse.json({ rows: [], limit: 50, offset: 0, has_more: false })),
    http.get('*/elitea_core/message_feedback/prompt_lib/00000002-0000-4000-8001-000000000000/:id', () => HttpResponse.json({ likes: 0, dislikes: 0 })),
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

function renderChat() {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 }, mutations: { retry: false } } });
  const conversation = { id: '00003544-0000-4000-8001-000000000000', uuid: UUID, name: 'QA5-pj4-hitl', participants: [USER, PIPELINE], message_groups: MESSAGE_GROUPS };
  function Root(): ReactElement {
    return (
      <QueryClientProvider client={queryClient}>
        <SocketClientContext.Provider value={createTestSocketClient()}>
          <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
            <ChatBox projectId={'00000002-0000-4000-8001-000000000000'} conversation={{ active: conversation }} user={{ id: '00000006-0000-4000-8001-000000000000', name: 'Reader', avatar: '' }} />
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

it('says the pipeline is paused, opens the run details, and Stop ends the paused run', async () => {
  const user = userEvent.setup();
  renderChat();

  expect(await screen.findByTestId('chat-run-status-pill')).toHaveTextContent('Pipeline paused — waiting for your input...');

  await user.click(screen.getByTestId('chat-runs-toggle-btn'));
  const viewer = screen.getByTestId('chat-transcript-viewer');
  expect(within(viewer).getByTestId('chat-transcript-step-row')).toHaveTextContent('In progress');

  await user.click(within(viewer).getByTestId('chat-pipeline-stop-button'));
  await waitFor(() => expect(stops).toEqual([RESPONSE_ID]));
  await waitFor(() => expect(screen.queryByTestId('chat-run-status-pill')).toBeNull());
  expect(screen.queryByTestId('chat-pipeline-stop-button')).toBeNull();
}, INTEGRATION_TIMEOUT_MS);
