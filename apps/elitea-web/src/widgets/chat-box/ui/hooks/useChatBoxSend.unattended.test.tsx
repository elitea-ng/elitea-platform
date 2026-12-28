import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, render } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { installTestEventSource, type TestEventSourceRegistry } from '@/shared/api/sse/testing';
import { resetConfigForTests } from '@/shared/config/get-config';
import { server } from '@/test/setup';

import { useChatBoxSend, type UseChatBoxSendResult } from './useChatBoxSend';
import { resolvedTarget } from './useChatBoxSend.floor';

const BASE = '/api/v2';
const CONVERSATION = '00000000-0000-4000-8000-0000000000ef';
const AGENT = { id: '00000042-0000-4000-8001-000000000000', entity_name: 'application', entity_settings: { agent_type: 'agent' } };
const PIPELINE_AS_APP = { id: '00000043-0000-4000-8001-000000000000', entity_name: 'application', entity_settings: { agent_type: 'pipeline' } };
const PIPELINE_ENTITY = { id: '00000044-0000-4000-8001-000000000000', entity_name: 'pipeline' };
const STATE_GRAPH_PIPELINE = { id: '00000045-0000-4000-8001-000000000000', entity_name: 'application', entity_settings: { agent_type: 'state_graph' } };
const GRANT = { grant_id: 'g-1', continue_step_limit: true, continue_output_limit: true, goal_check: true };

let registry: TestEventSourceRegistry;
let bodies: Record<string, unknown>[];

beforeEach(() => {
  registry = installTestEventSource();
  Object.assign(globalThis, { elitea_ui_config: { vite_server_url: BASE, vite_base_uri: '/', vite_public_project_id: 'public-1' } });
  resetConfigForTests();
  configureGeneratedClient({ baseUrl: BASE });
  bodies = [];
  server.use(
    http.post(`${BASE}/elitea_core/messages/prompt_lib/00000007-0000-4000-8001-000000000000/${CONVERSATION}`, async ({ request }) => {
      bodies.push((await request.json()) as Record<string, unknown>);
      return HttpResponse.json({ task_id: 'exec-1', events_url: '/api/v2/executions/00000007-0000-4000-8001-000000000000/exec-1/events', response_message_id: 'r-1', execution_generation: 'gen-1' });
    }),
  );
});

afterEach(() => {
  registry.restore();
  Reflect.deleteProperty(globalThis, 'elitea_ui_config');
  resetConfigForTests();
  resetGeneratedClient();
});

function mount(targetParticipant: Record<string, unknown>, participants: readonly unknown[]): () => UseChatBoxSendResult | undefined {
  let live: UseChatBoxSendResult | undefined;
  function Probe() {
    live = useChatBoxSend({
      deps: { createConversation: () => Promise.resolve(undefined), uploadAttachments: () => Promise.resolve({ success: true, uploaded: [] }) },
      setChatHistory: () => undefined,
      conversationUuid: CONVERSATION,
      projectId: '00000007-0000-4000-8001-000000000000',
      projectIdString: '00000007-0000-4000-8001-000000000000',
      target: resolvedTarget(targetParticipant),
      participants,
      unattended: () => GRANT,
    });
    return null;
  }
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  render(<QueryClientProvider client={client}><Probe /></QueryClientProvider>);
  return () => live;
}

describe('useChatBoxSend pipeline unattended guard', () => {
  it('carries unattended grant for an agent target', async () => {
    const live = mount(AGENT, [AGENT, PIPELINE_AS_APP]);
    await act(async () => {
      await live()?.startStreamedExecution({ conversationUuid: CONVERSATION, payload: { question: 'go', question_id: 'q-1', participant_id: '00000042-0000-4000-8001-000000000000' } });
    });
    expect(bodies).toHaveLength(1);
    expect(bodies[0]?.['unattended']).toEqual(GRANT);
  });

  it('omits unattended grant for pipeline targets and @-addressed pipeline turns', async () => {
    for (const pipeline of [PIPELINE_AS_APP, PIPELINE_ENTITY, STATE_GRAPH_PIPELINE]) {
      bodies = [];
      const live = mount(pipeline, [pipeline]);
      await act(async () => {
        await live()?.startStreamedExecution({
          conversationUuid: CONVERSATION,
          payload: { question: 'run pipeline', question_id: 'q-2', participant_id: pipeline['id'] },
        });
      });
      expect(bodies).toHaveLength(1);
      expect(Object.hasOwn(bodies[0] ?? {}, 'unattended')).toBe(false);
    }

    // Even when the composer default target is an agent, @/#-addressing a pipeline omits unattended.
    bodies = [];
    const live = mount(AGENT, [AGENT, PIPELINE_AS_APP]);
    await act(async () => {
      await live()?.startStreamedExecution({
        conversationUuid: CONVERSATION,
        payload: { question: '#Pipe go', question_id: 'q-3', addressedTo: ['00000043-0000-4000-8001-000000000000'] },
      });
    });
    expect(bodies).toHaveLength(1);
    expect(bodies[0]?.['participant_id']).toBe('00000043-0000-4000-8001-000000000000');
    expect(Object.hasOwn(bodies[0] ?? {}, 'unattended')).toBe(false);
  });

  it('resolves details and fails closed when an addressed application omits entity_settings.agent_type', async () => {
    const UNTYPED_PIPELINE = {
      id: '00000046-0000-4000-8001-000000000000',
      entity_name: 'application',
      entity_meta: { id: '00000246-0000-4000-8001-000000000000', project_id: '00000007-0000-4000-8001-000000000000' },
      entity_settings: { version_id: '00000346-0000-4000-8001-000000000000' },
    };
    const UNTYPED_CONFIRMED_AGENT = {
      id: '00000047-0000-4000-8001-000000000000',
      entity_name: 'application',
      entity_meta: { id: '00000247-0000-4000-8001-000000000000', project_id: '00000007-0000-4000-8001-000000000000' },
      entity_settings: { version_id: '00000347-0000-4000-8001-000000000000' },
    };
    const UNTYPED_MISSING_AGENT_TYPE = {
      id: '00000048-0000-4000-8001-000000000000',
      entity_name: 'application',
      entity_meta: { id: '00000248-0000-4000-8001-000000000000', project_id: '00000007-0000-4000-8001-000000000000' },
      entity_settings: { version_id: '00000348-0000-4000-8001-000000000000' },
    };
    const UNTYPED_FAILED_LOOKUP = {
      id: '00000049-0000-4000-8001-000000000000',
      entity_name: 'application',
      entity_meta: { id: '00000249-0000-4000-8001-000000000000', project_id: '00000007-0000-4000-8001-000000000000' },
      entity_settings: { version_id: '00000349-0000-4000-8001-000000000000' },
    };

    server.use(
      http.get('*/elitea_core/application/prompt_lib/00000007-0000-4000-8001-000000000000/:appId', ({ params }) => {
        if (params['appId'] === '00000246-0000-4000-8001-000000000000') {
          return HttpResponse.json({
            id: '00000246-0000-4000-8001-000000000000',
            versions: [{ id: '00000346-0000-4000-8001-000000000000', name: 'base' }],
            version_details: { id: '00000346-0000-4000-8001-000000000000', agent_type: 'pipeline' },
          });
        }
        if (params['appId'] === '00000247-0000-4000-8001-000000000000') {
          return HttpResponse.json({
            id: '00000247-0000-4000-8001-000000000000',
            versions: [{ id: '00000347-0000-4000-8001-000000000000', name: 'base' }],
            version_details: { id: '00000347-0000-4000-8001-000000000000', agent_type: 'agent' },
          });
        }
        if (params['appId'] === '00000248-0000-4000-8001-000000000000') {
          return HttpResponse.json({
            id: '00000248-0000-4000-8001-000000000000',
            versions: [{ id: '00000348-0000-4000-8001-000000000000', name: 'base' }],
            version_details: { id: '00000348-0000-4000-8001-000000000000' },
          });
        }
        return HttpResponse.json({ error: 'unavailable' }, { status: 500 });
      }),
    );

    const live = mount(AGENT, [
      AGENT,
      UNTYPED_PIPELINE,
      UNTYPED_CONFIRMED_AGENT,
      UNTYPED_MISSING_AGENT_TYPE,
      UNTYPED_FAILED_LOOKUP,
    ]);

    // 1. Resolved pipeline without entity_settings.agent_type -> omits unattended.
    bodies = [];
    await act(async () => {
      await live()?.startStreamedExecution({
        conversationUuid: CONVERSATION,
        payload: { question: '#Pipe go', question_id: 'q-4', addressedTo: ['00000046-0000-4000-8001-000000000000'] },
      });
    });
    expect(bodies[0]?.['participant_id']).toBe('00000046-0000-4000-8001-000000000000');
    expect(Object.hasOwn(bodies[0] ?? {}, 'unattended')).toBe(false);

    // 2. Detail response missing agent_type -> fails closed (omits unattended).
    bodies = [];
    await act(async () => {
      await live()?.startStreamedExecution({
        conversationUuid: CONVERSATION,
        payload: { question: '#Unknown go', question_id: 'q-5', addressedTo: ['00000048-0000-4000-8001-000000000000'] },
      });
    });
    expect(bodies[0]?.['participant_id']).toBe('00000048-0000-4000-8001-000000000000');
    expect(Object.hasOwn(bodies[0] ?? {}, 'unattended')).toBe(false);

    // 3. Failed lookup -> fails closed (omits unattended).
    bodies = [];
    await act(async () => {
      await live()?.startStreamedExecution({
        conversationUuid: CONVERSATION,
        payload: { question: '#Broken go', question_id: 'q-6', addressedTo: ['00000049-0000-4000-8001-000000000000'] },
      });
    });
    expect(bodies[0]?.['participant_id']).toBe('00000049-0000-4000-8001-000000000000');
    expect(Object.hasOwn(bodies[0] ?? {}, 'unattended')).toBe(false);

    // 4. Confirmed classic agent via fetched details -> includes unattended.
    bodies = [];
    await act(async () => {
      await live()?.startStreamedExecution({
        conversationUuid: CONVERSATION,
        payload: { question: '#Agent go', question_id: 'q-7', addressedTo: ['00000047-0000-4000-8001-000000000000'] },
      });
    });
    expect(bodies[0]?.['participant_id']).toBe('00000047-0000-4000-8001-000000000000');
    expect(bodies[0]?.['unattended']).toEqual(GRANT);
  });
});
