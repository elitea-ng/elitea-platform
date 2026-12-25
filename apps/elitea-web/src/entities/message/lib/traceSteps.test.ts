/**
 * #951 — the reopened conversation's pins. These assert the MAP, not the
 * render: what the light listing can and cannot restore is the whole question,
 * and `buildToolActions` (already covered) does the rest.
 */
import { describe, expect, it } from 'vitest';

import { normaliseAssistantMessage } from './normalise';
import { groupTraceStepsByMessageGroup, withMemberThinkingSteps } from './traceSteps';
import type { PersistedTraceSteps, TraceStepRow } from './traceSteps';
import type { MessageGroupWire } from './wire';

const ROWS: readonly TraceStepRow[] = [
  {
    id: '00000011-0000-4000-8001-000000000000',
    message_group_id: '00001121-0000-4000-8001-000000000000',
    kind: 'tool_call',
    tool_name: 'mock_tool_status',
    parent_agent_name: null,
    parent_agent_call_id: null,
    started_at: '2026-09-18T10:00:00Z',
    finished_at: '2026-09-18T10:00:02Z',
    is_error: false,
    attrs: { tool_meta: { display_name: 'Status', metadata: { toolkit_name: 'mock', toolkit_type: 'openapi' } } },
  },
  {
    id: '00000012-0000-4000-8001-000000000000',
    message_group_id: '00001121-0000-4000-8001-000000000000',
    kind: 'tool_call',
    tool_name: 'mock_tool_create',
    started_at: '2026-09-18T10:00:03Z',
    finished_at: '2026-09-18T10:00:04Z',
    is_error: true,
    attrs: null,
  },
  // A thinking step. The listing has already dropped the BLANK ones
  // (`has_visible_content`), so a listed one has something to show — just not
  // in this projection, which carries no `text`.
  { id: '00000013-0000-4000-8001-000000000000', message_group_id: '00001121-0000-4000-8001-000000000000', kind: 'thinking_step', started_at: '2026-09-18T10:00:01Z', is_error: false },
  { id: '00000014-0000-4000-8001-000000000000', message_group_id: '00001130-0000-4000-8001-000000000000', kind: 'tool_call', tool_name: 'other', is_error: false },
];

const EMPTY: PersistedTraceSteps = { toolCalls: [], thinkingSteps: [] };

function stepsFor(groupId: string): PersistedTraceSteps {
  return groupTraceStepsByMessageGroup(ROWS).get(groupId) ?? EMPTY;
}

function group(meta?: MessageGroupWire['meta']): MessageGroupWire {
  return {
    id: '00001121-0000-4000-8001-000000000000',
    uuid: 'group-uuid',
    content: 'answer',
    created_at: '2026-09-18T10:00:00Z',
    ...(meta === undefined ? {} : { meta }),
  };
}

describe('groupTraceStepsByMessageGroup', () => {
  it('keys rows by their message group, as strings, and splits the two kinds', () => {
    const grouped = groupTraceStepsByMessageGroup(ROWS);
    expect([...grouped.keys()].sort()).toEqual(['00001121-0000-4000-8001-000000000000', '00001130-0000-4000-8001-000000000000']);
    expect(stepsFor('00001121-0000-4000-8001-000000000000').toolCalls).toHaveLength(2);
    expect(stepsFor('00001121-0000-4000-8001-000000000000').thinkingSteps).toHaveLength(1);
  });

  it('carries the display sidecar and the error flag a resting pin draws', () => {
    const [status, create] = stepsFor('00001121-0000-4000-8001-000000000000').toolCalls;
    expect(status?.tool_meta?.display_name).toBe('Status');
    expect(status?.timestamp_finish).toBe('2026-09-18T10:00:02Z');
    expect(status?.error).toBeUndefined();
    expect(create?.is_error).toBe(true);
    expect(create?.status).toBe('error');
    expect(create?.error).toBeUndefined();
  });

  it('carries the row identity the modal fetches the body with', () => {
    expect(stepsFor('00001121-0000-4000-8001-000000000000').toolCalls[0]).toMatchObject({ trace_step_id: '00000011-0000-4000-8001-000000000000', trace_message_group_id: '00001121-0000-4000-8001-000000000000' });
    expect(stepsFor('00001121-0000-4000-8001-000000000000').thinkingSteps[0]).toMatchObject({ trace_step_id: '00000013-0000-4000-8001-000000000000', trace_message_group_id: '00001121-0000-4000-8001-000000000000' });
  });
});

describe('normaliseAssistantMessage with persisted trace steps', () => {
  it('builds the pins a reopened turn has no meta for, in step order', () => {
    const message = normaliseAssistantMessage(group({}), [], undefined, stepsFor('00001121-0000-4000-8001-000000000000'));
    // Sorted by timestamp: status (10:00:00), the thinking step (10:00:01),
    // then create (10:00:03).
    expect((message.toolActions ?? []).map((action) => action.name)).toEqual([
      'mock_tool_status',
      'Thinking step',
      'mock_tool_create',
    ]);
    expect((message.toolActions ?? [])[2]?.isError).toBe(true);
  });

  it('keeps a text-less thinking step only because it was restored from a row', () => {
    const [restored] = normaliseAssistantMessage(group({}), [], undefined, {
      toolCalls: [],
      thinkingSteps: stepsFor('00001121-0000-4000-8001-000000000000').thinkingSteps,
    }).toolActions ?? [];
    expect(restored).toMatchObject({ traceStepId: '00000013-0000-4000-8001-000000000000', traceMessageGroupId: '00001121-0000-4000-8001-000000000000' });
    // A LIVE text-less thinking step is still dropped — the source's own rule.
    expect(
      normaliseAssistantMessage(group({ thinking_steps: [{ text: '' }] }), [], undefined).toolActions ?? [],
    ).toEqual([]);
  });

  it('renders nothing extra when there are no persisted steps — the defect it closes', () => {
    expect(normaliseAssistantMessage(group({}), [], undefined).toolActions ?? []).toEqual([]);
  });

  it('leaves a turn that still carries its own meta.tool_calls alone', () => {
    const meta = { tool_calls: { a: { tool_name: 'from_meta', tool_run_id: 'a' } } } as MessageGroupWire['meta'];
    const message = normaliseAssistantMessage(group(meta), [], undefined, stepsFor('00001121-0000-4000-8001-000000000000'));
    expect((message.toolActions ?? []).map((action) => action.name)).toEqual(['from_meta']);
    expect((message.toolActions ?? [])[0]?.traceStepId).toBeUndefined();
  });

  it('includes coordinator thinking_step rows lacking parent_agent_name and deduplicates by trace_step_id', () => {
    const coordinatorThinking: TraceStepRow = {
      id: '00000099-0000-4000-8001-000000000000',
      message_group_id: '00001121-0000-4000-8001-000000000000',
      kind: 'thinking_step',
      parent_agent_name: null,
      started_at: '2026-09-18T10:00:01Z',
      finished_at: '2026-09-18T10:00:02Z',
      is_error: false,
      attrs: { response_metadata: { model_name: 'gpt-5.6-luna' } },
    };
    const merged = withMemberThinkingSteps(stepsFor('00001121-0000-4000-8001-000000000000'), {
      steps: [coordinatorThinking, ROWS[2], coordinatorThinking],
    });
    expect(merged?.thinkingSteps.map((s) => s.trace_step_id)).toEqual(['00000013-0000-4000-8001-000000000000', '00000099-0000-4000-8001-000000000000']);

    const message = normaliseAssistantMessage(group({}), [], undefined, merged);
    const erroredTool = (message.toolActions ?? []).find((action) => action.traceStepId === '00000012-0000-4000-8001-000000000000');
    expect(erroredTool?.status).toBe('error');
    expect(erroredTool?.isError).toBe(true);
    const coordStep = (message.toolActions ?? []).find((action) => action.traceStepId === '00000099-0000-4000-8001-000000000000');
    expect(coordStep?.parent_agent_name).toBeNull();
    expect(coordStep?.toolMeta).toMatchObject({ ls_model_name: 'gpt-5.6-luna' });
  });

  it('round-trips display_target, loaded_skill, agent_type, and fanout_v1 onto restored toolActions', () => {
    const semanticRows: readonly TraceStepRow[] = [
      {
        id: '00000201-0000-4000-8001-000000000000',
        message_group_id: '00001121-0000-4000-8001-000000000000',
        kind: 'tool_call',
        tool_name: 'run_skill_script',
        started_at: '2026-09-18T10:00:01Z',
        finished_at: '2026-09-18T10:00:02Z',
        is_error: false,
        attrs: {
          tool_meta: {
            display_target: 'scripts/generate_artifacts.py',
            loaded_skill: 'w3a-multi-artifact-skill',
            agent_type: 'pipeline',
          },
          metadata: {
            fanout_v1: { kind: 'parallel', ordinal: 1, total: 2 },
          },
        },
      },
    ];
    const message = normaliseAssistantMessage(group({}), [], undefined, groupTraceStepsByMessageGroup(semanticRows).get('00001121-0000-4000-8001-000000000000'));
    const [restored] = message.toolActions ?? [];
    expect(restored?.toolMeta).toMatchObject({
      display_target: 'scripts/generate_artifacts.py',
      loaded_skill: 'w3a-multi-artifact-skill',
      agent_type: 'pipeline',
      fanout_v1: { kind: 'parallel', ordinal: 1, total: 2 },
    });
  });

  it('forwards top-level row.model_name and row.finish_reason across F5 reload', () => {
    const topLevelRows: readonly TraceStepRow[] = [
      {
        id: '00000301-0000-4000-8001-000000000000',
        message_group_id: '00001121-0000-4000-8001-000000000000',
        kind: 'thinking_step',
        model_name: 'claude-sonnet-4',
        started_at: '2026-09-18T10:00:01Z',
        finished_at: '2026-09-18T10:00:02Z',
        attrs: { has_thinking: true, node_type: 'llm', langgraph_node: 'DraftNode' },
      },
      {
        id: '00000302-0000-4000-8001-000000000000',
        message_group_id: '00001121-0000-4000-8001-000000000000',
        kind: 'tool_call',
        tool_name: 'run_check',
        finish_reason: 'error',
        started_at: '2026-09-18T10:00:03Z',
        finished_at: '2026-09-18T10:00:04Z',
        attrs: { metadata: { node_type: 'code' } },
      },
    ];
    const message = normaliseAssistantMessage(group({}), [], undefined, groupTraceStepsByMessageGroup(topLevelRows).get('00001121-0000-4000-8001-000000000000'));
    const [llmAction, failedTool] = message.toolActions ?? [];
    expect(llmAction?.toolMeta).toMatchObject({ ls_model_name: 'claude-sonnet-4', node_type: 'llm', langgraph_node: 'DraftNode' });
    expect(llmAction?.['hasThinking']).toBe(true);
    expect(failedTool?.status).toBe('error');
    expect(failedTool?.isError).toBe(true);
  });
});
