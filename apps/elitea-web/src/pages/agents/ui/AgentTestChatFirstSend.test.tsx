/**
 * The agent test chat's first message and its attachments gate.
 *
 * - Issue 3568: an Enter pressed while the test conversation is still being
 *   created was dropped without a word (Send was closed for the create). It
 *   is now held and sent once the conversation exists, exactly once.
 * - Issue 3506: the attach button stayed enabled, and a dropped file became a
 *   chip, when the saved version has its Attachments switch off.
 */
import { cleanup, fireEvent, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { installTestEventSource, type TestEventSourceRegistry } from '@/shared/api/sse/testing';
import { resetConfigForTests } from '@/shared/config/get-config';
import { server } from '@/test/setup';

import { renderAgentsRoute } from '../__tests__/testRouter';
import { resetAgentTestConversationsForTests } from '../lib/useAgentTestConversation';
import { AgentTestChat } from './AgentTestChat';

const globals = globalThis as unknown as Record<string, unknown>;
const IDENTITY = { projectId: '00000009-0000-4000-8001-000000000000', applicationId: '00000042-0000-4000-8001-000000000000', agentName: 'My Agent', versionId: '00000007-0000-4000-8001-000000000000', agentType: 'openai', userId: '00000006-0000-4000-8001-000000000000' };
const USER = { id: '00000006-0000-4000-8001-000000000000', name: 'Test user', avatar: '' };
const UUID = '00000000-0000-4000-8000-000000000abc';
let streams: TestEventSourceRegistry;
let scrollIntoView: PropertyDescriptor | undefined;

const created = {
  id: '00000501-0000-4000-8001-000000000000',
  uuid: UUID,
  name: 'My Agent',
  source: 'editor_test',
  is_private: true,
  meta: { is_hidden: true, editor_test: { revision: 1, actor_id: '00000006-0000-4000-8001-000000000000', project_id: '00000009-0000-4000-8001-000000000000', application_id: '00000042-0000-4000-8001-000000000000', application_version_id: '00000007-0000-4000-8001-000000000000' } },
  participants: [
    { id: '900', entity_name: 'user', entity_meta: { id: '00000006-0000-4000-8001-000000000000' } },
    { id: '00000901-0000-4000-8001-000000000000', entity_name: 'application', entity_meta: { id: '00000042-0000-4000-8001-000000000000', project_id: '00000009-0000-4000-8001-000000000000' }, entity_settings: { version_id: '00000007-0000-4000-8001-000000000000', agent_type: 'openai' } },
  ],
};

interface Routes {
  readonly creates: unknown[];
  readonly admitted: Record<string, unknown>[];
}

/** `pending` holds the create, the way the reporter's throttled network did. */
function installRoutes(pending: Promise<void>, createStatus = 200): Routes {
  const creates: unknown[] = [];
  const admitted: Record<string, unknown>[] = [];
  server.use(
    http.post('*/elitea_core/conversations/prompt_lib/:projectId', async ({ request }) => {
      creates.push(await request.json());
      await pending;
      return createStatus === 200
        ? HttpResponse.json(created)
        : HttpResponse.json({ error: 'Agent has an attachment that cannot run here.' }, { status: createStatus });
    }),
    http.post('*/elitea_core/messages/prompt_lib/00000009-0000-4000-8001-000000000000/:uuid', async ({ request }) => {
      admitted.push((await request.json()) as Record<string, unknown>);
      return HttpResponse.json({
        task_id: `run-${String(admitted.length)}`,
        response_message_id: '20000000-0000-4000-8000-000000000001',
        events_url: `/api/v2/executions/00000009-0000-4000-8001-000000000000/run-${String(admitted.length)}/events`,
      });
    }),
    http.put('*/elitea_core/entity_settings/prompt_lib/:projectId/:conversationId/:participantId', async ({ request }) =>
      HttpResponse.json({ entity_settings: await request.json() }),
    ),
    http.get('*/elitea_core/application/prompt_lib/00000009-0000-4000-8001-000000000000/00000042-0000-4000-8001-000000000000', () =>
      HttpResponse.json({ id: '00000042-0000-4000-8001-000000000000', name: 'My Agent', versions: [{ id: '00000007-0000-4000-8001-000000000000', name: 'base' }], version_details: { id: '00000007-0000-4000-8001-000000000000', agent_type: 'openai' } }),
    ),
    http.get('*/elitea_core/message_traces/prompt_lib/00000009-0000-4000-8001-000000000000/:conversationId', () =>
      HttpResponse.json({ rows: [], limit: 50, offset: 0, has_more: false }),
    ),
    http.get('*/configurations/models/:projectId', () =>
      HttpResponse.json({ items: [{ name: 'gpt-4o', display_name: 'GPT-4o', project_id: '00000009-0000-4000-8001-000000000000', default: true }], default_model_name: 'gpt-4o' }),
    ),
    http.get('*/configurations/tts_voices/*', () => HttpResponse.json({ items: [] })),
  );
  return { creates, admitted };
}

function held(): { readonly pending: Promise<void>; readonly release: () => void } {
  let release = (): void => undefined;
  const pending = new Promise<void>((resolve) => {
    release = resolve;
  });
  return { pending, release };
}

beforeEach(() => {
  scrollIntoView = Object.getOwnPropertyDescriptor(Element.prototype, 'scrollIntoView');
  Object.defineProperty(Element.prototype, 'scrollIntoView', { configurable: true, writable: true, value: vi.fn() });
  globals['elitea_ui_config'] = { vite_server_url: '/api/v2', vite_base_uri: '/', vite_public_project_id: 'public-1' };
  resetConfigForTests();
  configureGeneratedClient({ baseUrl: '/api/v2' });
  resetAgentTestConversationsForTests();
  streams = installTestEventSource();
});

afterEach(async () => {
  cleanup();
  await new Promise((resolve) => setTimeout(resolve, 50));
  streams.restore();
  if (scrollIntoView) Object.defineProperty(Element.prototype, 'scrollIntoView', scrollIntoView);
  else Reflect.deleteProperty(Element.prototype, 'scrollIntoView');
  delete globals['elitea_ui_config'];
  resetConfigForTests();
  resetGeneratedClient();
});

describe('issue 3568: Enter while the test conversation is being created', () => {
  it('sends the message once the conversation exists, and only once', async () => {
    const user = userEvent.setup();
    const create = held();
    const routes = installRoutes(create.pending);
    renderAgentsRoute(<AgentTestChat identity={IDENTITY} user={USER} isDirty={false} attachmentsEnabled />, '/agents/latest/00000042-0000-4000-8001-000000000000', { projectId: '00000009-0000-4000-8001-000000000000' });
    const input = await screen.findByTestId('chat-message-input');

    await user.click(input);
    await waitFor(() => expect(routes.creates).toHaveLength(1));
    await user.paste('Hello');
    // Two Enters during the create: one held send, not two.
    await user.keyboard('{Enter}');
    await user.keyboard('{Enter}');
    expect(routes.admitted).toHaveLength(0);

    create.release();

    await waitFor(() => expect(routes.admitted).toHaveLength(1));
    expect(routes.admitted[0]).toMatchObject({ conversation_uuid: UUID, participant_id: '00000901-0000-4000-8001-000000000000', payload: { user_input: 'Hello' } });
    await waitFor(() => expect(input).toHaveValue(''));
    expect(routes.creates).toHaveLength(1);
    // The one admitted turn opened its stream: the run settled into one send, and nothing else is pending.
    await waitFor(() => expect(streams.getOpen()).toHaveLength(1));
    expect(routes.admitted).toHaveLength(1);
  });

  it('releases the hold when the text is edited during setup, and sends nothing on its own', async () => {
    const user = userEvent.setup();
    const create = held();
    const routes = installRoutes(create.pending);
    renderAgentsRoute(<AgentTestChat identity={IDENTITY} user={USER} isDirty={false} attachmentsEnabled />, '/agents/latest/00000042-0000-4000-8001-000000000000', { projectId: '00000009-0000-4000-8001-000000000000' });
    const input = await screen.findByTestId('chat-message-input');

    await user.click(input);
    await waitFor(() => expect(routes.creates).toHaveLength(1));
    await user.paste('Hello');
    await user.keyboard('{Enter}');
    // The user changes their mind before the chat is ready.
    await user.keyboard(' again');
    create.release();

    // Setup finished: Send opens with the edited text still in the box, unsent.
    await waitFor(() => expect(screen.getByTestId('chat-send-button')).toBeEnabled());
    expect(input).toHaveValue('Hello again');
    expect(routes.admitted).toHaveLength(0);
    expect(streams.getOpen()).toHaveLength(0);
  });

  it('keeps the text and shows the notice when the create fails, and sends nothing', async () => {
    const user = userEvent.setup();
    const create = held();
    const routes = installRoutes(create.pending, 400);
    renderAgentsRoute(<AgentTestChat identity={IDENTITY} user={USER} isDirty={false} attachmentsEnabled />, '/agents/latest/00000042-0000-4000-8001-000000000000', { projectId: '00000009-0000-4000-8001-000000000000' });
    const input = await screen.findByTestId('chat-message-input');

    await user.click(input);
    await waitFor(() => expect(routes.creates).toHaveLength(1));
    await user.paste('Hello');
    await user.keyboard('{Enter}');
    create.release();

    expect(await screen.findByTestId('agent-test-chat-error')).toBeInTheDocument();
    expect(input).toHaveValue('Hello');
    expect(routes.admitted).toHaveLength(0);
  });
});

describe('issue 3506: the saved version has Attachments off', () => {
  it('disables the attach button and drops no file into the composer', async () => {
    const user = userEvent.setup();
    const create = held();
    create.release();
    installRoutes(create.pending);
    renderAgentsRoute(<AgentTestChat identity={IDENTITY} user={USER} isDirty={false} attachmentsEnabled={false} />, '/agents/latest/00000042-0000-4000-8001-000000000000', { projectId: '00000009-0000-4000-8001-000000000000' });
    const input = await screen.findByTestId('chat-message-input');
    await user.click(input);

    await waitFor(() => expect(screen.getByRole('button', { name: 'attach files' })).toBeDisabled());
    const file = new File(['class Qa5MarkerParser: pass'], 'qa5_target.py', { type: 'text/x-python' });
    fireEvent.drop(input, { dataTransfer: { files: [file] } });
    fireEvent.paste(input, { clipboardData: { items: [{ kind: 'file', getAsFile: () => file }] } });
    expect(screen.queryByText('qa5_target.py')).not.toBeInTheDocument();
  });

  it('keeps the attach button enabled when the saved version has Attachments on', async () => {
    const user = userEvent.setup();
    const create = held();
    create.release();
    installRoutes(create.pending);
    renderAgentsRoute(<AgentTestChat identity={IDENTITY} user={USER} isDirty={false} attachmentsEnabled />, '/agents/latest/00000042-0000-4000-8001-000000000000', { projectId: '00000009-0000-4000-8001-000000000000' });
    await user.click(await screen.findByTestId('chat-message-input'));

    await waitFor(() => expect(screen.getByRole('button', { name: 'attach files' })).toBeEnabled());
  });
});
