import { describe, expect, it } from 'vitest';

import type { ChatMessage } from './convertMessagesToChatHistory.types';
import { hasPipelinePauseCard } from './transcriptPipelineRuns';

function messageWithInterrupts(interrupts: readonly Record<string, unknown>[]): ChatMessage {
  return {
    id: 'a1',
    role: 'assistant',
    name: 'Assistant',
    content: '',
    createdAt: '2026-12-30T10:00:00Z',
    hitlInterrupts: interrupts,
  } as ChatMessage;
}

describe('hasPipelinePauseCard', () => {
  it('returns true for a root pipeline_hitl or pipeline_static interrupt', () => {
    expect(hasPipelinePauseCard(messageWithInterrupts([{ guardrail_type: 'pipeline_hitl', node_name: 'Review' }]))).toBe(true);
    expect(hasPipelinePauseCard(messageWithInterrupts([{ guardrail_type: 'pipeline_static', node_name: 'Gate' }]))).toBe(true);
  });

  it('returns false when a pipeline pause card carries parent agent ancestry', () => {
    expect(
      hasPipelinePauseCard(messageWithInterrupts([{ guardrail_type: 'pipeline_hitl', parent_agent_name: 'Coordinator' }])),
    ).toBe(false);
    expect(
      hasPipelinePauseCard(messageWithInterrupts([{ guardrail_type: 'pipeline_static', parent_agent_call_id: 'call-1' }])),
    ).toBe(false);
    expect(
      hasPipelinePauseCard(
        messageWithInterrupts([{ guardrail_type: 'pipeline_hitl', parent_agent_path: [{ name: 'ETL', call_id: 'c1' }] }]),
      ),
    ).toBe(false);
  });

  it('accepts an explicit empty parent_agent_path and ignores non-pipeline interrupts', () => {
    expect(
      hasPipelinePauseCard(messageWithInterrupts([{ guardrail_type: 'pipeline_hitl', parent_agent_path: [] }])),
    ).toBe(true);
    expect(
      hasPipelinePauseCard(messageWithInterrupts([{ guardrail_type: 'sensitive_tool' }])),
    ).toBe(false);
  });
});
