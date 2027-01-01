/**
 * ADR-0050 D7c through the REAL `ChatBox` (issue 1625): in a conversation with
 * two agents and nothing picked, an unaddressed message goes to the agent the
 * history last addressed. Three consumers need that target: the start body
 * (`participant_id`), the stream reducer's identity (the answer's
 * `participantId`) and the attachments gate (whose version it reads). The
 * pure helpers are tested on their own; this pins the JOIN in the composition
 * root, where dropping the target from one consumer used to pass every test.
 *
 * Only the network is substituted: MSW for REST, the `EventSource` double for
 * the stream, the in-memory socket client.
 */
import { useState, type ReactElement } from 'react';

import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider, createMemoryHistory, createRootRoute, createRouter } from '@tanstack/react-router';
import { act, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';

import type { MessageGroupWire } from '@/entities/message';
import type { ChatMessage } from '@/features/chat-messages';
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
const UUID = '00000000-0000-4000-8000-000000001625';
const EVENTS_URL = '/api/v2/executions/00000002-0000-4000-8001-000000000000/exec-1625/events';
const RESPONSE_ID = '00000000-0000-4000-8000-0000000016a0';
const GENERATION = '00000000-0000-4000-8000-0000000016b0';

const USER = { id: '00000900-0000-4000-8001-000000000000', entity_name: 'user', entity_meta: { id: '00000006-0000-4000-8001-000000000000' }, meta: { user_name: 'Reader' } };
const AGENT_A = { id: '00000901-0000-4000-8001-000000000000', entity_name: 'application', entity_meta: { id: '00000143-0000-4000-8001-000000000000', project_id: '00000002-0000-4000-8001-000000000000', name: 'Agent A' }, entity_settings: { version_id: '00000164-0000-4000-8001-000000000000' } };
const AGENT_B = { id: '00000902-0000-4000-8001-000000000000', entity_name: 'application', entity_meta: { id: '00000144-0000-4000-8001-000000000000', project_id: '00000002-0000-4000-8001-000000000000', name: 'Agent B' }, entity_settings: { version_id: '00000165-0000-4000-8001-000000000000' } };

/** A asked first, then B: the history last addressed B. */
function group(id: string, fields: Partial<MessageGroupWire> & { readonly content: string; readonly role: string }): MessageGroupWire {
  return { id: `00000000-0000-4000-8000-00000000${String(id).padStart(4, '0')}`, created_at: `2026-11-09T10:0${id}:00Z`, meta: {},
    message_items: [{ id, item_details: { content: fields.content } }], ...fields };
}
const HISTORY = [
  group('00000001-0000-4000-8001-000000000000', { role: 'user', author_participant_id: '00000900-0000-4000-8001-000000000000', sent_to_id: '00000901-0000-4000-8001-000000000000', content: 'hi A' }),
  group('00000002-0000-4000-8001-000000000000', { role: 'assistant', author_participant_id: '00000901-0000-4000-8001-000000000000', reply_to_id: '00000900-0000-4000-8001-000000000000', content: 'A here' }),
  group('00000003-0000-4000-8001-000000000000', { role: 'user', author_participant_id: '00000900-0000-4000-8001-000000000000', sent_to_id: '00000902-0000-4000-8001-000000000000', content: 'hi B' }),
  group('00000004-0000-4000-8001-000000000000', { role: 'assistant', author_participant_id: '00000902-0000-4000-8001-000000000000', reply_to_id: '00000900-0000-4000-8001-000000000000', content: 'B here' }),
];
const CONVERSATION = { id: UUID, name: 'Two agents', participants: [USER, AGENT_A, AGENT_B], message_groups: HISTORY };

/**
 * B's version allows attachments, A's does not; until details arrive the gate reads OFF, so ENABLED says it read B's.
 * Each version has its own toolkit tool, so the tools "Run to completion" offers say whose version they came from.
 */
function application(id: string, versionId: string, internalTools: readonly string[], toolkit: string) {
  return { id, name: `Agent ${id.slice(5, 8)}`, versions: [{ id: versionId, name: 'base' }],
    version_details: { id: versionId, meta: { internal_tools: internalTools }, tools: [{ toolkit_name: toolkit, selected_tools: ['merge'] }] } };
}

let registry: TestEventSourceRegistry;
let applicationReads: string[];
let startBodies: Record<string, unknown>[];
let history: readonly ChatMessage[];
let scrollIntoView: PropertyDescriptor | undefined;

beforeEach(() => {
  registry = installTestEventSource();
  applicationReads = [];
  startBodies = [];
  history = [];
  vi.stubGlobal('elitea_ui_config', { vite_server_url: '/api/v2', vite_base_uri: '/', vite_public_project_id: 'public' });
  scrollIntoView = Object.getOwnPropertyDescriptor(Element.prototype, 'scrollIntoView');
  Object.defineProperty(Element.prototype, 'scrollIntoView', { configurable: true, writable: true, value: vi.fn() });
  resetConfigForTests();
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    http.get('*/elitea_core/application/prompt_lib/00000002-0000-4000-8001-000000000000/:id', ({ params }) => {
      applicationReads.push(String(params['id']));
      return HttpResponse.json(params['id'] === '00000143-0000-4000-8001-000000000000' ? application('00000143-0000-4000-8001-000000000000', '00000164-0000-4000-8001-000000000000', [], 'toolkit_a') : application('00000144-0000-4000-8001-000000000000', '00000165-0000-4000-8001-000000000000', ['attachments'], 'toolkit_b'));
    }),
    http.post(`*/elitea_core/messages/prompt_lib/00000002-0000-4000-8001-000000000000/${UUID}`, async ({ request }) => {
      startBodies.push(await request.json() as Record<string, unknown>);
      return HttpResponse.json({ execution_id: 'exec-1625', response_message_id: RESPONSE_ID, execution_generation: GENERATION, events_url: EVENTS_URL });
    }),
    http.get('*/configurations/models/00000002-0000-4000-8001-000000000000', () => HttpResponse.json({ items: [{ name: 'fixture-model', project_id: '00000002-0000-4000-8001-000000000000', default: true }], default_model_name: 'fixture-model' })),
    // FU-345: the deployment's attachment types, pinned. Unpinned, the global
    // generated mock answers with random categories, each one present or not;
    // when none is, the deployment "accepts no attachment types" and the
    // Attach row stays off whatever the agent allows (about one run in four).
    http.get('*/elitea_core/index_types/prompt_lib/00000002-0000-4000-8001-000000000000', () => HttpResponse.json({ items: [], total: 0, document_types: { pdf: 'application/pdf' } })),
    // Auto-discovery is available: unpinned, the generated mock answers at random, and an unavailable one hides the toggle.
    http.get('*/elitea_core/runtime_capabilities', () => HttpResponse.json({ worker: 'rust', internal_tools: {}, hidden_toolkit_types: [], chat_discovery: { available: true } })),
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

function renderChat(): void {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 }, mutations: { retry: false } } });
  const socketClient = createTestSocketClient();
  function Root(): ReactElement {
    return (
      <QueryClientProvider client={queryClient}>
        <SocketClientContext.Provider value={socketClient}>
          <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
            {/* No `participant`: nothing is picked, so the history decides. */}
            <ChatBox projectId={'00000002-0000-4000-8001-000000000000'} conversation={{ active: CONVERSATION }} user={{ id: '00000006-0000-4000-8001-000000000000', name: 'Reader', avatar: '' }}
              setChatHistory={(next) => { if (typeof next !== 'function') history = next as readonly ChatMessage[]; }} />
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
  render(<RouterProvider router={router} />);
}

it('sends to, attributes the answer to, and gates attachments on the agent the history last addressed', async () => {
  const user = userEvent.setup();
  renderChat();

  // "To:" names B.
  expect(await screen.findByTestId('chat-floor-target')).toHaveTextContent('Agent B');
  // So does the empty message field (issue 4063).
  expect(screen.getByTestId('chat-message-input')).toHaveAttribute('placeholder', 'Reply to Agent B…');

  // The attachments gate read B's version (attachments on), never A's. The
  // version read, then the gate's re-render, run behind the whole ChatBox
  // tree: on a loaded coverage shard that took longer than the default 5 s
  // (CI run 42854760710), so these two waits get the 10 s ceiling the other
  // whole-widget tests use. A gate that never opens still fails.
  const versionRead = { timeout: 10_000 };
  await waitFor(() => expect(applicationReads).toContain('00000144-0000-4000-8001-000000000000'), versionRead);
  await user.click(screen.getByTestId('plus-menu-button'));
  await waitFor(() => expect(screen.getByTestId('plus-menu-attachments')).toHaveAttribute('aria-disabled', 'false'), versionRead);
  expect(applicationReads).not.toContain('00000143-0000-4000-8001-000000000000');
  await user.keyboard('{Escape}');

  // "Run to completion" offers B's tools: the grant names tools of the agent the send goes to.
  await user.click(await screen.findByTestId('chat-run-to-completion-open'));
  expect(await screen.findByTestId('unattended-sensitive-tools')).toHaveTextContent('toolkit_b/merge');
  expect(screen.getByTestId('unattended-sensitive-tools')).not.toHaveTextContent('toolkit_a');
  await user.keyboard('{Escape}');

  // The start request carries B's participant id.
  const input = await screen.findByTestId('chat-message-input');
  await user.click(input);
  await user.keyboard('who answers?');
  await waitFor(() => expect(screen.getByTestId('chat-send-button')).toBeEnabled());
  await user.keyboard('{Enter}');
  await waitFor(() => expect(registry.getOpen()).toHaveLength(1));
  expect(startBodies).toHaveLength(1);
  expect(startBodies[0]).toMatchObject({ participant_id: '00000902-0000-4000-8001-000000000000' });

  // The stream reducer attributes a frame that names no participant to B.
  act(() => {
    registry.emit('execution.node_event', JSON.stringify({ type: 'agent_start', stream_id: UUID, message_id: RESPONSE_ID,
      execution_generation: GENERATION, response_metadata: {}, created_at: '2026-11-09T10:10:00Z' }), '1');
  });
  await waitFor(() => expect(history.find((message) => message.id === RESPONSE_ID)?.participantId).toBe('00000902-0000-4000-8001-000000000000'));
  // Nothing in the turn (the optimistic question, the streamed answer) moved the gate to A.
  expect(applicationReads).not.toContain('00000143-0000-4000-8001-000000000000');
}, INTEGRATION_TIMEOUT_MS);

it('routes explicit null ("Switch to model") to unpinned Orchestrator with Option A badge & toggle', async () => {
  const user = userEvent.setup();
  const requests: { url: string; body: Record<string, unknown> }[] = [];
  const DUMMY = { id: '00000903-0000-4000-8001-000000000000', entity_name: 'dummy' };
  const CONVERSATION_WITH_DUMMY = { ...CONVERSATION, participants: [USER, AGENT_A, AGENT_B, DUMMY] };
  server.use(
    http.post(`*/elitea_core/messages/prompt_lib/00000002-0000-4000-8001-000000000000/${UUID}`, async ({ request }) => {
      requests.push({ url: request.url, body: (await request.json()) as Record<string, unknown> });
      return HttpResponse.json({ execution_id: 'exec-orch', response_message_id: RESPONSE_ID, execution_generation: GENERATION, events_url: EVENTS_URL });
    }),
  );

  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 }, mutations: { retry: false } } });
  const socketClient = createTestSocketClient();
  function Root(): ReactElement {
    return (
      <QueryClientProvider client={queryClient}>
        <SocketClientContext.Provider value={socketClient}>
          <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
            <ChatBox
              projectId={'00000002-0000-4000-8001-000000000000'}
              conversation={{ active: CONVERSATION_WITH_DUMMY }}
              participant={{ active: null }}
              user={{ id: '00000006-0000-4000-8001-000000000000', name: 'Reader', avatar: '' }}
              setChatHistory={(next) => { if (typeof next !== 'function') history = next as readonly ChatMessage[]; }}
            />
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
  render(<RouterProvider router={router} />);

  const toggle = await screen.findByTestId('chat-orchestrator-toggle');
  expect(toggle).toHaveAttribute('aria-pressed', 'true');
  expect(toggle).toHaveTextContent('Orchestrator');

  const input = await screen.findByTestId('chat-message-input');
  await user.click(input);
  await user.keyboard('delegate to ops agent');
  await waitFor(() => expect(screen.getByTestId('chat-send-button')).toBeEnabled());
  await user.keyboard('{Enter}');
  await waitFor(() => expect(registry.getOpen()).toHaveLength(1));
  expect(requests).toHaveLength(1);
  expect(requests[0]?.url).toContain('execution_contract=agent.execute.orchestrator.v1');
  expect(requests[0]?.body).toMatchObject({ participant_id: '00000903-0000-4000-8001-000000000000', orchestrator: { enabled: true } });

  // Finish the turn with Main's terminal full_message frame so the composer re-enables, then toggle Orchestrator off for raw LLM chat.
  act(() => {
    registry.emit('execution.node_event', JSON.stringify({ type: 'full_message', stream_id: UUID, message_id: RESPONSE_ID,
      execution_generation: GENERATION, content: 'Delegated reply', response_metadata: {}, created_at: '2026-11-09T10:11:00Z' }), '1');
  });
  await waitFor(() => expect(toggle).toBeEnabled());
  await user.click(toggle);
  expect(toggle).toHaveAttribute('aria-pressed', 'false');
  expect(toggle).toHaveTextContent('Direct LLM');

  await user.click(input);
  await user.keyboard('raw question');
  await waitFor(() => expect(screen.getByTestId('chat-send-button')).toBeEnabled());
  await user.keyboard('{Enter}');
  await waitFor(() => expect(requests).toHaveLength(2));
  expect(requests[1]?.url).toContain('execution_contract=agent.execute.adhoc.v1');
  expect(requests[1]?.body).toMatchObject({ participant_id: '00000903-0000-4000-8001-000000000000', orchestrator: { enabled: false } });
}, INTEGRATION_TIMEOUT_MS);

/** The keys of the rows that + > Modules lists now; closes the menu again. */
async function moduleRows(user: ReturnType<typeof userEvent.setup>): Promise<{ readonly keys: readonly (string | null)[]; readonly askUserOn: boolean | undefined }> {
  await user.click(screen.getByTestId('plus-menu-button'));
  await user.click(await screen.findByTestId('plus-menu-tools'));
  const rows = await screen.findAllByTestId('plus-submenu-item');
  const askUser = rows.find((row) => row.getAttribute('data-item-key') === 'ask_user')?.querySelector<HTMLInputElement>('input[type="checkbox"]');
  const seen = { keys: rows.map((row) => row.getAttribute('data-item-key')), askUserOn: askUser?.checked };
  await user.keyboard('{Escape}{Escape}');
  return seen;
}

it('+ > Modules leaves out what the Orchestrator always has, and lists it for the plain model and for an agent (issue 4109)', async () => {
  const user = userEvent.setup();
  const always = ['ask_user', 'pyodide', 'subagents'];
  const conversation = { ...CONVERSATION, id: '00000000-0000-4000-8000-000000004109', meta: { internal_tools: ['ask_user', 'planner'] }, participants: [USER, AGENT_A, AGENT_B, { id: '00000903-0000-4000-8001-000000000000', entity_name: 'dummy' }] };
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 }, mutations: { retry: false } } });
  const socketClient = createTestSocketClient();
  function Root(): ReactElement {
    const [active, setActive] = useState<unknown>(null);
    return (
      <QueryClientProvider client={queryClient}>
        <SocketClientContext.Provider value={socketClient}>
          <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
            <button type="button" onClick={() => setActive(AGENT_A)}>pick agent</button>
            <button type="button" onClick={() => setActive(null)}>pick model</button>
            <ChatBox projectId={'00000002-0000-4000-8001-000000000000'} conversation={{ active: conversation }} participant={{ active, onChange: setActive }} user={{ id: '00000006-0000-4000-8001-000000000000', name: 'Reader', avatar: '' }} />
          </ThemeProvider>
        </SocketClientContext.Provider>
      </QueryClientProvider>
    );
  }
  render(<RouterProvider router={createRouter({
    routeTree: createRootRoute({ component: Root }),
    history: createMemoryHistory({ initialEntries: ['/'] }),
    context: { auth: { getSelectedProjectId: () => '2' } },
  })} />);

  // The Orchestrator answers.
  expect(await screen.findByTestId('chat-orchestrator-toggle')).toHaveAttribute('aria-pressed', 'true');
  const orchestrated = await moduleRows(user);
  expect(orchestrated.keys).toContain('planner');
  for (const key of always) expect(orchestrated.keys).not.toContain(key);

  // The plain model: every switch is back, with the value the chat stores.
  await user.click(screen.getByTestId('chat-orchestrator-toggle'));
  const plain = await moduleRows(user);
  expect(plain.keys).toEqual(expect.arrayContaining(['planner', ...always]));
  expect(plain.askUserOn).toBe(true);

  // The Orchestrator again, then an agent: the agent is not the Orchestrator, so its switches show.
  await user.click(screen.getByTestId('chat-orchestrator-toggle'));
  expect((await moduleRows(user)).keys).not.toContain('ask_user');
  await user.click(screen.getByRole('button', { name: 'pick agent' }));
  await waitFor(() => expect(screen.queryByTestId('chat-orchestrator-toggle')).not.toBeInTheDocument());
  expect((await moduleRows(user)).keys).toEqual(expect.arrayContaining(always));

  // Back to the model: the Orchestrator still answers.
  await user.click(screen.getByRole('button', { name: 'pick model' }));
  await screen.findByTestId('chat-orchestrator-toggle');
  expect((await moduleRows(user)).keys).not.toContain('ask_user');
}, INTEGRATION_TIMEOUT_MS);
