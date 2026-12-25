import { describe, expect, it } from 'vitest';

import { buildToolActions, type ToolActionDraft } from '@/entities/message/lib/toolActions';
import { groupTraceStepsByMessageGroup } from '@/entities/message/lib/traceSteps';
import type { MessageGroupWire } from '@/entities/message/lib/wire';

import { applyChatStreamFrame } from './chatStreamReducer';
import { sha256Hex } from '@/shared/lib/hash/sha256';
import { convertMessagesToChatHistory } from './convertMessagesToChatHistory';
import type { ChatMessage } from './convertMessagesToChatHistory.types';
import { extractNodeChildPipelineState } from './transcriptPipelineRuns';
import { buildTranscriptRuns } from './transcriptRuns';
import {
  buildStateEntries,
  isInternalStateKey,
  MAX_STATE_JSON_BYTES,
  parseBoundedJsonRecord,
  parsePureJsonPipelineAnswer,
  persistedPipelineFields,
  readPipelineStatePayload,
  visibleStateKeyCount,
} from './pipelineStateView';

const MSG_ID = '11111111-1111-4111-8111-111111111111';

describe('V4 pipeline reload metadata forwarding and live state reducer', () => {
  it('preserves code_lifecycle_v1, code_result_v1, pipeline_node_v1, fanout_summary_v1, and pipeline_state_v1 across F5 reload', () => {
    const grouped = groupTraceStepsByMessageGroup([
      {
        id: '00000101-0000-4000-8001-000000000000',
        message_group_id: '00000042-0000-4000-8001-000000000000',
        kind: 'tool_call',
        tool_name: 'transform_items / execution',
        started_at: '2026-12-08T10:00:00Z',
        finished_at: '2026-12-08T10:00:01Z',
        attrs: {
          node_type: 'code',
          language: 'python',
          code_lifecycle_v1: { schema: 'code_lifecycle_v1', node_id: 'transform_items', phase: 'execution', status: 'completed', duration_ms: 420 },
          code_result_v1: { schema: 'code_result_v1', node_id: 'transform_items', ok: true, result: { total: 3 } },
          pipeline_node_v1: { schema: 'pipeline_node_v1', node_type: 'code', node_id: 'transform_items' },
          fanout_summary_v1: { schema: 'fanout_summary_v1', kind: 'map', join: 'append', destination: 'items', on_error: 'continue' },
          pipeline_state_v1: { schema: 'pipeline_state_v1', state: { items: [1, 2, 3], __graph_internal: true }, writers: { items: 'transform_items' } },
        },
      },
    ]);

    const groupWire: MessageGroupWire = {
      id: '00000042-0000-4000-8001-000000000000',
      uuid: MSG_ID,
      author_participant_id: 'pipeline-bot',
      sent_to_id: 'user-1',
      reply_to_id: '00000041-0000-4000-8001-000000000000',
      content: 'Done',
      created_at: '2026-12-08T10:00:00Z',
      meta: {
        is_pipeline: true,
        pipeline_state_v1: {
          schema: 'pipeline_state_v1',
          state: { answer: 'ready', messages: ['hidden'], hitl_flag: false },
          writers: { answer: 'Printer' },
        },
      },
      message_items: [{ id: '00000001-0000-4000-8001-000000000000', item_details: { content: 'Done' } }],
    };

    const steps = grouped.get('00000042-0000-4000-8001-000000000000')!;
    const actions = buildToolActions([], steps.toolCalls, '2026-12-08T10:00:00Z', undefined, undefined);
    expect(actions[0]?.toolMeta?.['node_type']).toBe('code');
    expect(actions[0]?.toolMeta?.['language']).toBe('python');
    expect(actions[0]?.toolMeta?.['code_lifecycle_v1']).toMatchObject({ phase: 'execution', node_id: 'transform_items' });
    expect(actions[0]?.toolMeta?.['code_result_v1']).toMatchObject({ ok: true });
    expect(actions[0]?.toolMeta?.['pipeline_node_v1']).toMatchObject({ node_id: 'transform_items' });
    expect(actions[0]?.toolMeta?.['fanout_summary_v1']).toMatchObject({ destination: 'items', join: 'append' });

    const history = convertMessagesToChatHistory([groupWire], [], undefined, grouped);
    expect(history[0]?.isPipeline).toBe(true);
    expect(history[0]?.pipelineState).toEqual({ answer: 'ready', messages: ['hidden'], hitl_flag: false });
    expect(history[0]?.pipelineStateWriters).toEqual({ answer: 'Printer' });
  });

  it('captures agent_on_transitional_edge state snapshots + StateModifier row and stays inert when state is absent', () => {
    const seed: readonly ChatMessage[] = [
      { id: MSG_ID, role: 'assistant', name: 'Pipeline', content: '', createdAt: '2026-12-08T10:00:00Z', isStreaming: true },
    ];

    // Legacy transition frame without response_metadata.state remains referentially inert
    const inertHistory = applyChatStreamFrame(seed, {
      type: 'agent_on_transitional_edge',
      message_id: MSG_ID,
      content: null,
      response_metadata: { langgraph_node: 'agent', next_step: 'tools' },
    });
    expect(inertHistory).toBe(seed);

    // Live pipeline state snapshot captures state, writers, child state, and live StateModifier row
    const afterRoot = applyChatStreamFrame(seed, {
      type: 'agent_on_transitional_edge',
      message_id: MSG_ID,
      content: null,
      response_metadata: {
        langgraph_node: 'normalize_inputs',
        next_step: 'code_calc',
        state: { items: ['a', 'b'], __internal: 1, messages: ['ignore'] },
      },
    });
    expect(afterRoot[0]?.isPipeline).toBe(true);
    expect(afterRoot[0]?.pipelineState).toEqual({ items: ['a', 'b'], __internal: 1, messages: ['ignore'] });
    expect(afterRoot[0]?.pipelineStateWriters).toEqual({ items: 'normalize_inputs', __internal: 'normalize_inputs', messages: 'normalize_inputs' });
    expect(afterRoot[0]?.toolActions?.[0]?.name).toBe('normalize_inputs');
    expect((afterRoot[0]?.toolActions?.[0] as unknown as ToolActionDraft)?.toolMeta?.['node_type']).toBe('state_modifier');

    const afterChild = applyChatStreamFrame(afterRoot, {
      type: 'agent_on_transitional_edge',
      message_id: MSG_ID,
      content: null,
      response_metadata: {
        langgraph_node: 'child_step',
        parent_agent_call_id: 'call-child-1',
        state: { sub_key: 'val' },
      },
    });
    expect(afterChild[0]?.childPipelineStates).toEqual({
      'call-child-1': { state: { sub_key: 'val' }, writers: { sub_key: 'child_step' } },
    });
  });

  it('filters internal pipeline keys by default and detects pure JSON vs prose answers', () => {
    expect(isInternalStateKey('__start__')).toBe(true);
    expect(isInternalStateKey('messages')).toBe(true);
    expect(isInternalStateKey('chat_history')).toBe(true);
    expect(isInternalStateKey('state_types')).toBe(true);
    expect(isInternalStateKey('hitl_pause')).toBe(true);
    expect(isInternalStateKey('parallel_tasks')).toBe(true);
    expect(isInternalStateKey('_pipeline_blocked')).toBe(true);
    expect(isInternalStateKey('final_report')).toBe(false);

    const state = {
      __hidden: 1,
      messages: [],
      chat_history: [],
      state_types: {},
      hitl_token: 'secret',
      parallel_tasks: [],
      _pipeline_blocked: false,
      summary: 'ok',
    };
    expect(visibleStateKeyCount(state)).toBe(1);
    expect(buildStateEntries(state, { summary: 'Printer' }, false).map((e) => e.key)).toEqual(['summary']);
    expect(buildStateEntries(state, { summary: 'Printer' }, true).length).toBe(8);

    expect(parsePureJsonPipelineAnswer('{"ok": true, "count": 2}')).toEqual({ ok: true, count: 2 });
    expect(parsePureJsonPipelineAnswer('```json\n[1, 2, 3]\n```')).toEqual([1, 2, 3]);
    expect(parsePureJsonPipelineAnswer('Here is the result:\n{"ok": true}')).toBeUndefined();
  });

  it('aligns with Wave 5B pipeline_state_v1 metadata envelope, lazy trace reload handle, dedups edge rows, and blocks prototype/size attacks', () => {
    const seed: readonly ChatMessage[] = [
      { id: MSG_ID, role: 'assistant', name: 'Pipeline', content: '', createdAt: '2026-12-08T10:00:00Z', isStreaming: true },
    ];
    // Wave 5B live frame: envelope metadata sits in pipeline_state_v1; actual state JSON sits in tool_output
    const afterLive = applyChatStreamFrame(seed, {
      type: 'agent_tool_end',
      message_id: MSG_ID,
      content: null,
      response_metadata: {
        tool_run_id: 'state-1',
        tool_name: 'MyPipeline / state',
        tool_output: JSON.stringify({ summary: 'done', __graph_internal: true }),
        metadata: {
          node_type: 'pipeline_state',
          pipeline_state_v1: { revision: 1, keys: ['summary', '__graph_internal'], internal_keys: ['__graph_internal'], truncated: true },
        },
        application_details: { version_details: { agent_type: 'pipeline' } },
      },
    });
    expect(afterLive[0]?.isPipeline).toBe(true);
    expect(afterLive[0]?.pipelineState).toEqual({ summary: 'done', __graph_internal: true });
    expect(afterLive[0]?.pipelineStateMeta).toMatchObject({ keys: ['summary', '__graph_internal'], internalKeys: ['__graph_internal'], truncated: true });
    expect(Object.hasOwn(afterLive[0]?.pipelineState ?? {}, 'revision')).toBe(false);

    // Reload preserves lazy traceStepId & key count when list response omits tool_output, and infers isPipeline from root actions
    const persisted = persistedPipelineFields(undefined, [
      {
        traceStepId: '00000077-0000-4000-8001-000000000000',
        traceMessageGroupId: '00000042-0000-4000-8001-000000000000',
        toolMeta: {
          node_type: 'pipeline_state',
          pipeline_state_v1: { revision: 1, keys: ['summary', 'messages'], internal_keys: ['messages'], truncated: false },
        },
      },
    ]);
    expect(persisted.isPipeline).toBe(true);
    expect(persisted.pipelineState).toBeUndefined();
    expect(persisted.pipelineStateMeta).toMatchObject({ traceStepId: '00000077-0000-4000-8001-000000000000', traceMessageGroupId: '00000042-0000-4000-8001-000000000000', keys: ['summary', 'messages'] });
    expect(visibleStateKeyCount(persisted.pipelineState, persisted.pipelineStateMeta)).toBe(1);

    // Prototype safety & strict byte cap before JSON.parse
    const pollutedInput = '{"__proto__": {"polluted": true}, "constructor": "x", "toString": "safe", "ok": 1}';
    const parsedSafe = parseBoundedJsonRecord(pollutedInput);
    expect(parsedSafe).toBeDefined();
    expect(({} as Record<string, unknown>)['polluted']).toBeUndefined();
    expect(Object.hasOwn(parsedSafe!, '__proto__')).toBe(true);
    expect(buildStateEntries(parsedSafe!, undefined, false).find((e) => e.key === 'toString')?.writer).toBeUndefined();
    expect(readPipelineStatePayload({ revision: 1, keys: ['a'], internal_keys: [], truncated: false })?.state).toBeUndefined();
    const oversized = `{"k":"${'a'.repeat(MAX_STATE_JSON_BYTES + 8)}"}`;
    expect(parsePureJsonPipelineAnswer(oversized)).toBeUndefined();
    expect(parseBoundedJsonRecord(oversized)).toBeUndefined();

    // Duplicate edge-* synthetic row pruned when matching pipeline_node_v1 row arrives
    const withEdge = applyChatStreamFrame(seed, {
      type: 'agent_on_transitional_edge',
      message_id: MSG_ID,
      content: null,
      response_metadata: { langgraph_node: 'Normalize', next_step: 'CodeStep', state: { count: 2 } },
    });
    expect(withEdge[0]?.toolActions?.some((a) => String((a as unknown as ToolActionDraft).id).startsWith('edge-Normalize-'))).toBe(true);
    const afterNode = applyChatStreamFrame(withEdge, {
      type: 'agent_tool_end',
      message_id: MSG_ID,
      content: null,
      response_metadata: {
        tool_run_id: 'pn-1',
        tool_name: 'Normalize',
        metadata: { pipeline_node_v1: { node_type: 'state_modifier', node_id: 'Normalize', target_node: 'CodeStep' } },
      },
    });
    expect(afterNode[0]?.toolActions?.some((a) => String((a as unknown as ToolActionDraft).id).startsWith('edge-Normalize-'))).toBe(false);

    // Child pipeline state matching by normalized parent_agent_path key returns both state & writers
    const withChildPath = applyChatStreamFrame(seed, {
      type: 'agent_on_transitional_edge',
      message_id: MSG_ID,
      content: null,
      response_metadata: {
        langgraph_node: 'ChildStep',
        parent_agent_path: [{ name: 'SubPipe', call_id: 'call-sub-1' }],
        state: { child_out: 'ok' },
      },
    });
    const childDraft = {
      type: 'tool',
      status: 'complete',
      timestamp: '2026-12-08T10:00:00Z',
      created_at: '2026-12-08T10:00:00Z',
      ended_at: '2026-12-08T10:00:00Z',
      parent_agent_path: [{ name: 'SubPipe', call_id: 'call-sub-1' }],
    } as unknown as ToolActionDraft;
    expect(extractNodeChildPipelineState(withChildPath[0]!, [childDraft])).toEqual({
      state: { child_out: 'ok' },
      writers: { child_out: 'ChildStep' },
    });
  });

  it('handles live partial_message fanout_summary_v1 progress, chunked pipeline_state fallback, and child Saved Pipeline scoping', () => {
    const seed: readonly ChatMessage[] = [
      { id: MSG_ID, role: 'assistant', name: 'Agent', content: '', createdAt: '2026-12-08T10:00:00Z', isStreaming: true },
    ];
    // 1) Ordinary non-trace partial_message leaves history referentially untouched
    expect(applyChatStreamFrame(seed, { type: 'partial_message', message_id: MSG_ID, response_metadata: { tool_calls: {} } })).toBe(seed);

    // 2) Live partial_message fanout_summary_v1 updates counters while keeping processing status before agent_tool_end
    const started = applyChatStreamFrame(seed, {
      type: 'agent_tool_start',
      message_id: MSG_ID,
      response_metadata: { tool_run_id: 'fan-1', tool_name: 'MapStep', metadata: { node_type: 'map' } },
    });
    const partial1 = applyChatStreamFrame(started, {
      type: 'partial_message',
      message_id: MSG_ID,
      response_metadata: {
        tool_calls: {
          'fan-1': {
            tool_run_id: 'fan-1',
            tool_name: 'MapStep',
            finish_reason: null,
            timestamp_finish: null,
            metadata: { node_type: 'map', fanout_summary_v1: { kind: 'map', node: 'batch', total: 3, completed: 1, running: 2, remaining: 0 } },
          },
        },
      },
    });
    expect((partial1[0]?.toolActions?.[0] as unknown as ToolActionDraft)?.status).toBe('processing');
    expect((partial1[0]?.toolActions?.[0] as unknown as ToolActionDraft)?.toolMeta?.['fanout_summary_v1']).toMatchObject({ completed: 1, running: 2 });

    // 3) Root steerable Agent calling a child Saved Pipeline keeps isPipeline=false and scopes child state
    const childPath = [{ name: 'ChildPipe', call_id: 'call-pipe-1' }];
    const withChildWrapper = applyChatStreamFrame(seed, {
      type: 'agent_tool_start',
      message_id: MSG_ID,
      response_metadata: {
        tool_run_id: 'call-pipe-1',
        tool_name: 'ChildPipe',
        metadata: { original_name: 'ChildPipe', toolkit_type: 'pipeline', parent_agent_call_id: 'call-pipe-1', parent_agent_path: childPath },
      },
    });
    const withChildState = applyChatStreamFrame(withChildWrapper, {
      type: 'agent_tool_end',
      message_id: MSG_ID,
      content: null,
      response_metadata: {
        tool_run_id: 'child-state-1',
        tool_name: 'ChildPipe / state',
        tool_output: JSON.stringify({ child_result: 42 }),
        metadata: { node_type: 'pipeline_state', pipeline_state_v1: { revision: 1, keys: ['child_result'], internal_keys: [], truncated: false }, parent_agent_path: childPath },
      },
    });
    expect(withChildState[0]?.isPipeline).toBeUndefined();
    expect(withChildState[0]?.pipelineState).toBeUndefined();
    expect(withChildState[0]?.childPipelineStates?.[JSON.stringify([['ChildPipe', 'call-pipe-1']])]).toMatchObject({ state: { child_result: 42 } });
    const runs = buildTranscriptRuns(withChildState);
    expect(runs.find((r) => r.id.startsWith('pipeline:'))).toBeUndefined();
    const childRun = runs.find((r) => r.name === 'ChildPipe');
    expect(childRun).toMatchObject({ isPipeline: true, steerable: false, pipelineState: { child_result: 42 } });

    // 4) Chunked pipeline_state frame falls back to assembled reduced toolOutputs when rm.tool_output is empty
    const stateJson = '{"chunkedKey":"assembled"}';
    const withChunkStart = applyChatStreamFrame(seed, {
      type: 'agent_tool_start',
      message_id: MSG_ID,
      response_metadata: { tool_run_id: 'st-chunk', tool_name: 'Pipe / state', metadata: { node_type: 'pipeline_state' } },
    });
    const withChunk = applyChatStreamFrame(withChunkStart, {
      type: 'agent_tool_output_chunk',
      message_id: MSG_ID,
      content: stateJson,
      response_metadata: { tool_output_chunk: { tool_call_id: 'st-chunk', index: 0, total: 1, tool_output_sha256: sha256Hex(stateJson) } },
    });
    const afterChunkEnd = applyChatStreamFrame(withChunk, {
      type: 'agent_tool_end',
      message_id: MSG_ID,
      content: null,
      response_metadata: {
        tool_run_id: 'st-chunk',
        tool_name: 'Pipe / state',
        tool_output: '',
        tool_output_chunks: { total: 1, tool_output_sha256: sha256Hex(stateJson) },
        metadata: { node_type: 'pipeline_state', pipeline_state_v1: { revision: 1, keys: ['chunkedKey'], internal_keys: [], truncated: false } },
      },
    });
    expect(afterChunkEnd[0]?.isPipeline).toBe(true);
    expect(afterChunkEnd[0]?.pipelineState).toEqual({ chunkedKey: 'assembled' });
  });

  it('uses authorName / assistantName for root pipeline node instead of message.name human sender email', () => {
    const withEmailName: ChatMessage = {
      id: 'm-name-1',
      role: 'assistant',
      name: 'admin@centry.user',
      authorName: 'Wave 4 Support Router Pipeline v2',
      content: 'Routed.',
      createdAt: '2026-12-08T10:00:00Z',
      isPipeline: true,
    };
    expect(buildTranscriptRuns([withEmailName])[0]?.name).toBe('Wave 4 Support Router Pipeline v2');

    const withAssistantFallback: ChatMessage = {
      id: 'm-name-2',
      role: 'assistant',
      name: 'admin@centry.user',
      content: 'Routed.',
      createdAt: '2026-12-08T10:00:00Z',
      isPipeline: true,
    };
    expect(buildTranscriptRuns([withAssistantFallback], { assistantName: 'Wave 4 Support Router Pipeline v2' })[0]?.name).toBe(
      'Wave 4 Support Router Pipeline v2',
    );
    expect(buildTranscriptRuns([withAssistantFallback])[0]?.name).toBe('Pipeline');
  });

  it('hydrates child Saved Pipeline pipeline_state_v1 writers and lazy trace handle across F5 reload', () => {
    const childPath = [{ name: 'ChildPipe', call_id: 'call-pipe-9' }];
    const scopeKey = JSON.stringify([['ChildPipe', 'call-pipe-9']]);
    const persisted = persistedPipelineFields(
      { is_pipeline: false },
      [
        {
          parent_agent_call_id: 'call-pipe-9',
          parent_agent_path: childPath,
          traceStepId: '00000077-0000-4000-8001-000000000000',
          traceMessageGroupId: '00000901-0000-4000-8001-000000000000',
          toolMeta: {
            node_type: 'pipeline_state',
            parent_agent_call_id: 'call-pipe-9',
            parent_agent_path: childPath,
            pipeline_state_v1: {
              revision: 1,
              keys: ['answer', 'score'],
              internal_keys: [],
              truncated: false,
              writers: { answer: 'Printer', score: 'code_1' },
            },
          },
        },
      ],
    );
    expect(persisted.childPipelineStates?.[scopeKey]).toEqual({
      state: {},
      writers: { answer: 'Printer', score: 'code_1' },
      meta: {
        keys: ['answer', 'score'],
        internalKeys: [],
        truncated: false,
        writers: { answer: 'Printer', score: 'code_1' },
        traceStepId: '00000077-0000-4000-8001-000000000000',
        traceMessageGroupId: '00000901-0000-4000-8001-000000000000',
      },
    });
    const reloadedMsg: ChatMessage = {
      id: 'm-child-f5',
      role: 'assistant',
      name: 'Agent',
      content: 'Done.',
      createdAt: '2026-12-09T10:00:00Z',
      childPipelineStates: persisted.childPipelineStates,
      toolActions: [
        {
          id: 'call-pipe-9',
          type: 'tool',
          name: 'ChildPipe',
          original_name: 'ChildPipe',
          status: 'complete',
          parent_agent_call_id: 'call-pipe-9',
          parent_agent_path: childPath,
          toolMeta: { original_name: 'ChildPipe', toolkit_type: 'pipeline', parent_agent_call_id: 'call-pipe-9', parent_agent_path: childPath },
        } as never,
      ],
    };
    const runs = buildTranscriptRuns([reloadedMsg]);
    const childRun = runs.find((r) => r.name === 'ChildPipe');
    expect(childRun).toMatchObject({
      isPipeline: true,
      pipelineStateWriters: { answer: 'Printer', score: 'code_1' },
      pipelineStateMeta: { traceStepId: '00000077-0000-4000-8001-000000000000', traceMessageGroupId: '00000901-0000-4000-8001-000000000000' },
    });
  });

  it('stamps hasThinking=false on settled empty child llm steps while keeping real thinking and error steps', () => {
    const childPath = [{ name: 'Researcher', call_id: 'call-sub-1' }];
    const seed: readonly ChatMessage[] = [
      { id: MSG_ID, role: 'assistant', name: 'Agent', content: '', createdAt: '2026-12-09T10:00:00Z', isStreaming: true },
    ];
    const afterEnd = applyChatStreamFrame(seed, {
      type: 'agent_llm_end',
      message_id: MSG_ID,
      content: null,
      response_metadata: {
        parent_agent_name: 'Researcher',
        parent_agent_call_id: 'call-sub-1',
        parent_agent_path: childPath,
        thinking_steps: [
          {
            tool_run_id: 'child-empty-llm',
            text: '',
            thinking: '',
            timestamp_start: '2026-12-09T10:00:01Z',
            timestamp_finish: '2026-12-09T10:00:01Z',
            parent_agent_name: 'Researcher',
            parent_agent_call_id: 'call-sub-1',
            parent_agent_path: childPath,
          },
          {
            tool_run_id: 'child-pretool-commentary',
            text: 'Checking MCP...',
            thinking: '',
            timestamp_start: '2026-12-09T10:00:01Z',
            timestamp_finish: '2026-12-09T10:00:02Z',
            parent_agent_name: 'Researcher',
            parent_agent_call_id: 'call-sub-1',
            parent_agent_path: childPath,
          },
          {
            tool_run_id: 'child-real-think',
            text: '',
            thinking: 'Inspecting workspace symbols.',
            timestamp_start: '2026-12-09T10:00:02Z',
            timestamp_finish: '2026-12-09T10:00:03Z',
            parent_agent_name: 'Researcher',
            parent_agent_call_id: 'call-sub-1',
            parent_agent_path: childPath,
          },
        ],
      },
    });
    const actions = (afterEnd[0]?.toolActions ?? []) as readonly ToolActionDraft[];
    const emptyLlm = actions.find((a) => a.id === 'child-empty-llm');
    const pretoolCommentary = actions.find((a) => a.id === 'child-pretool-commentary');
    const realThink = actions.find((a) => a.id === 'child-real-think');
    expect(emptyLlm?.['hasThinking']).toBe(false);
    expect(pretoolCommentary?.['hasThinking']).toBe(false);
    expect(realThink?.['hasThinking']).toBe(true);

    const runs = buildTranscriptRuns(afterEnd);
    const researcherRun = runs.find((r) => r.name === 'Researcher');
    expect(researcherRun?.steps.map((s) => s.id)).toEqual([
      'child-pretool-commentary',
      'child-real-think',
    ]);
    expect(researcherRun?.steps[0]?.summaryText).toBe('Checking MCP...');

    // Root pipeline_state_v1 with writers-only envelope merges writers cleanly even without incomingState.
    const rootWritersOnly = applyChatStreamFrame(seed, {
      type: 'agent_tool_end',
      message_id: MSG_ID,
      content: null,
      response_metadata: {
        tool_run_id: 'root-writers-1',
        tool_name: 'Pipe / state',
        tool_output: '',
        metadata: {
          node_type: 'pipeline_state',
          pipeline_state_v1: {
            revision: 1,
            keys: ['answer'],
            internal_keys: [],
            truncated: false,
            writers: { answer: 'Printer' },
          },
        },
      },
    });
    expect(rootWritersOnly[0]?.pipelineStateWriters).toEqual({ answer: 'Printer' });
  });
});
