import { useEffect } from 'react';
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { buildToolActions } from '@/entities/message/lib/toolActions';
import { groupTraceStepsByMessageGroup, type TraceStepRow } from '@/entities/message/lib/traceSteps';
import type { ToolCallStepWire } from '@/entities/message/lib/wire';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import type { ChatMessage } from '../../lib/convertMessagesToChatHistory.types';
import { extractBriefFromToolInputs } from '../../lib/transcriptBrief';
import { buildTranscriptRuns } from '../../lib/transcriptRuns';
import { TraceStepDetailContext, type TraceStepLoader } from '../../model/traceStepDetail';
import { TranscriptViewerProvider, useTranscriptViewer } from '../../model/transcriptViewerContext';
import { TranscriptViewerPane } from './TranscriptViewerPane';

const AT = '2026-12-09T12:00:00Z';

function OpenRunOnMount({ runId }: { readonly runId: string }) {
  const viewer = useTranscriptViewer();
  useEffect(() => {
    viewer?.openRun(runId);
  }, [runId, viewer]);
  return <TranscriptViewerPane />;
}

function buildLiveActions(toolCalls: readonly ToolCallStepWire[]) {
  return buildToolActions([], toolCalls, AT, undefined, undefined) as unknown as ChatMessage['toolActions'];
}

function buildActionsFromRows(rows: readonly TraceStepRow[], groupId: string) {
  const grouped = groupTraceStepsByMessageGroup(rows).get(String(groupId))!;
  return buildToolActions(grouped.thinkingSteps, grouped.toolCalls, AT, undefined, undefined) as unknown as ChatMessage['toolActions'];
}

describe('Real Task brief resolution, lazy hydration, and Parallel CodeNode scoping', () => {
  it('extractBriefFromToolInputs handles empty, JSON-encoded, priority keys, arbitrary objects, and strings', () => {
    expect(extractBriefFromToolInputs(undefined)).toBeUndefined();
    expect(extractBriefFromToolInputs(null)).toBeUndefined();
    expect(extractBriefFromToolInputs('')).toBeUndefined();
    expect(extractBriefFromToolInputs('  {} ')).toBeUndefined();
    expect(extractBriefFromToolInputs('[]')).toBeUndefined();
    expect(extractBriefFromToolInputs({})).toBeUndefined();
    expect(extractBriefFromToolInputs([])).toBeUndefined();
    expect(extractBriefFromToolInputs('null')).toBeUndefined();
    expect(extractBriefFromToolInputs({ task: '  Summarize gold metrics  ' })).toBe('Summarize gold metrics');
    expect(extractBriefFromToolInputs(JSON.stringify({ task: 'Encoded task' }))).toBe('Encoded task');
    expect(extractBriefFromToolInputs({ prompt: 'Run audit' })).toBe('Run audit');
    expect(extractBriefFromToolInputs({ input: 'Payload input' })).toBe('Payload input');
    expect(extractBriefFromToolInputs({ region: 'EMEA' })).toContain('"region": "EMEA"');
    expect(extractBriefFromToolInputs('<script>alert(1)</script>Audit')).toBe('<script>alert(1)</script>Audit');
  });

  it('uses preceding user prompt for root pipeline, prefers wrapper brief over fanout {}, and scopes parallel CodeNode branches', () => {
    const userMsg: ChatMessage = {
      id: 'u1',
      role: 'user',
      name: 'User',
      content: 'Run Mini-ETL for EMEA',
      createdAt: AT,
    };
    const liveCalls: ToolCallStepWire[] = [
      {
        tool_run_id: 'live-101',
        tool_name: 'gold_js_calc',
        timestamp_start: AT,
        timestamp_finish: AT,
        tool_inputs: {},
        metadata: {
          parent_agent_name: 'gold_js_calc',
          parent_agent_call_id: 'fo1_js',
          node_type: 'fanout_member',
          parent_agent_path: [{ name: 'gold_js_calc', call_id: 'fo1_js', sibling_ordinal: 2 }],
          fanout_v1: { activation: 'act1', kind: 'parallel', member: 'gold_js_calc', node: 'parallel_gold', ordinal: 2, total: 3 },
        },
      },
      {
        tool_run_id: 'live-102',
        tool_name: 'gold_js_calc / result',
        timestamp_start: AT,
        timestamp_finish: AT,
        tool_inputs: {},
        tool_output: '{"gold":42}',
        metadata: {
          parent_agent_name: 'gold_js_calc',
          parent_agent_call_id: 'fo1_js',
          langgraph_node: 'gold_js_calc',
          original_name: 'gold_js_calc',
          node_type: 'code',
          language: 'javascript',
          parent_agent_path: [{ name: 'gold_js_calc', call_id: 'fo1_js', sibling_ordinal: 2 }],
          code_result_v1: {
            revision: 1,
            execution_id: 'exec-1',
            generation: '1',
            activation_id: 'a'.repeat(64),
            node_id: 'gold_js_calc',
            language: 'javascript',
            status: 'completed',
            phase_timings_ms: { preparation: 10, hydration: 0, execution: 15 },
            output_keys: ['gold'],
            output_truncated: false,
          },
        },
      },
      {
        tool_run_id: 'live-103',
        tool_name: 'w3a-saved-analyst',
        timestamp_start: AT,
        timestamp_finish: AT,
        tool_inputs: {},
        metadata: {
          parent_agent_name: 'w3a-saved-analyst',
          parent_agent_call_id: 'fo1_agent',
          node_type: 'fanout_member',
          parent_agent_path: [{ name: 'w3a-saved-analyst', call_id: 'fo1_agent', sibling_ordinal: 1 }],
          fanout_v1: { activation: 'act1', kind: 'parallel', member: 'w3a-saved-analyst', node: 'parallel_gold', ordinal: 1, total: 3 },
        },
      },
      {
        tool_run_id: 'live-104',
        tool_name: 'w3a-saved-analyst',
        toolkit_type: 'application',
        timestamp_start: AT,
        timestamp_finish: AT,
        tool_inputs: { task: 'Analyze bronze rows for anomalies' },
        metadata: {
          parent_agent_name: 'w3a-saved-analyst',
          parent_agent_call_id: 'fo1_agent',
          toolkit_type: 'application',
          agent_type: 'application',
          parent_agent_path: [{ name: 'w3a-saved-analyst', call_id: 'fo1_agent', sibling_ordinal: 1 }],
          fanout_v1: { activation: 'act1', kind: 'parallel', member: 'w3a-saved-analyst', node: 'parallel_gold', ordinal: 1, total: 3 },
        },
      },
      {
        tool_run_id: 'live-105',
        tool_name: 'reverse',
        toolkit_type: 'mcp',
        timestamp_start: AT,
        timestamp_finish: AT,
        tool_inputs: { text: 'hello' },
        tool_output: 'olleh',
        metadata: {
          parent_agent_name: 'w3a-saved-analyst',
          parent_agent_call_id: 'fo1_agent',
          toolkit_type: 'mcp',
          parent_agent_path: [{ name: 'w3a-saved-analyst', call_id: 'fo1_agent', sibling_ordinal: 1 }],
        },
      },
      {
        tool_run_id: 'live-106',
        tool_name: 'empty-wrapper-agent',
        timestamp_start: AT,
        timestamp_finish: AT,
        tool_inputs: {},
        metadata: {
          parent_agent_name: 'empty-wrapper-agent',
          parent_agent_call_id: 'fo1_empty',
          node_type: 'fanout_member',
          parent_agent_path: [{ name: 'empty-wrapper-agent', call_id: 'fo1_empty', sibling_ordinal: 3 }],
          fanout_v1: { activation: 'act1', kind: 'parallel', member: 'empty-wrapper-agent', node: 'parallel_gold', ordinal: 3, total: 3 },
        },
      },
      {
        tool_run_id: 'live-107',
        tool_name: 'empty-wrapper-agent',
        toolkit_type: 'application',
        timestamp_start: AT,
        timestamp_finish: AT,
        tool_inputs: {},
        metadata: {
          parent_agent_name: 'empty-wrapper-agent',
          parent_agent_call_id: 'fo1_empty',
          toolkit_type: 'application',
          agent_type: 'application',
          parent_agent_path: [{ name: 'empty-wrapper-agent', call_id: 'fo1_empty', sibling_ordinal: 3 }],
          fanout_v1: { activation: 'act1', kind: 'parallel', member: 'empty-wrapper-agent', node: 'parallel_gold', ordinal: 3, total: 3 },
        },
      },
      {
        tool_run_id: 'live-108',
        tool_name: 'reverse',
        toolkit_type: 'mcp',
        timestamp_start: AT,
        timestamp_finish: AT,
        tool_inputs: { text: 'do-not-steal' },
        tool_output: 'laets-ton-od',
        metadata: {
          parent_agent_name: 'empty-wrapper-agent',
          parent_agent_call_id: 'fo1_empty',
          toolkit_type: 'mcp',
          parent_agent_path: [{ name: 'empty-wrapper-agent', call_id: 'fo1_empty', sibling_ordinal: 3 }],
        },
      },
    ];
    const assistantMsg: ChatMessage = {
      id: 'a1',
      role: 'assistant',
      name: 'MedallionPipeline',
      content: 'Done',
      createdAt: AT,
      isPipeline: true,
      toolActions: buildLiveActions(liveCalls),
    };

    const withPromptRuns = buildTranscriptRuns([userMsg, assistantMsg], { isPipelineConversation: true });
    const rootWithPrompt = withPromptRuns.find((r) => r.id === 'pipeline:a1');
    expect(rootWithPrompt?.brief).toBe('Run Mini-ETL for EMEA');
    expect(rootWithPrompt?.steps.some((s) => s.name === 'gold_js_calc')).toBe(false);

    const codeRun = withPromptRuns.find((r) => r.name === 'gold_js_calc');
    expect(codeRun?.brief).toBe('');
    expect(codeRun?.briefTraceStep).toBeUndefined();

    const analystRun = withPromptRuns.find((r) => r.name === 'w3a-saved-analyst');
    expect(analystRun?.brief).toBe('Analyze bronze rows for anomalies');

    const emptyAgentRun = withPromptRuns.find((r) => r.name === 'empty-wrapper-agent');
    expect(emptyAgentRun?.brief).toBe('');
    expect(emptyAgentRun?.briefTraceStep).toBeUndefined();

    const noPromptRuns = buildTranscriptRuns([assistantMsg], { isPipelineConversation: true });
    expect(noPromptRuns.find((r) => r.id === 'pipeline:a1')?.brief).toBe('');
  });

  it('lazily hydrates Task brief on F5 reload when wrapper toolInputs is absent, never steals inner tool args, and skips CodeNode fetches', async () => {
    const user = userEvent.setup();
    const restoredSteps: TraceStepRow[] = [
      {
        id: '00000201-0000-4000-8001-000000000000',
        message_group_id: '00000080-0000-4000-8001-000000000000',
        kind: 'tool_call',
        tool_name: 'saved-analyst',
        parent_agent_name: 'saved-analyst',
        parent_agent_call_id: 'fo1_a',
        started_at: AT,
        finished_at: AT,
        attrs: {
          metadata: {
            node_type: 'fanout_member',
            parent_agent_path: [{ name: 'saved-analyst', call_id: 'fo1_a', sibling_ordinal: 1 }],
          },
        },
      },
      {
        id: '00000202-0000-4000-8001-000000000000',
        message_group_id: '00000080-0000-4000-8001-000000000000',
        kind: 'tool_call',
        tool_name: 'saved-analyst',
        parent_agent_name: 'saved-analyst',
        parent_agent_call_id: 'fo1_a',
        started_at: AT,
        finished_at: AT,
        attrs: {
          metadata: {
            toolkit_type: 'application',
            agent_type: 'application',
            parent_agent_path: [{ name: 'saved-analyst', call_id: 'fo1_a', sibling_ordinal: 1 }],
          },
        },
      },
      {
        id: '00000203-0000-4000-8001-000000000000',
        message_group_id: '00000080-0000-4000-8001-000000000000',
        kind: 'tool_call',
        tool_name: 'empty-code-branch / result',
        parent_agent_name: 'empty-code-branch',
        parent_agent_call_id: 'fo1_b',
        started_at: AT,
        finished_at: AT,
        attrs: {
          langgraph_node: 'empty-code-branch',
          original_name: 'empty-code-branch',
          node_type: 'code',
          language: 'javascript',
          parent_agent_path: [{ name: 'empty-code-branch', call_id: 'fo1_b', sibling_ordinal: 2 }],
          code_result_v1: {
            revision: 1,
            execution_id: 'e1',
            generation: '1',
            activation_id: 'b'.repeat(64),
            node_id: 'empty-code-branch',
            language: 'javascript',
            status: 'completed',
            phase_timings_ms: { execution: 5 },
            output_keys: ['out'],
            output_truncated: false,
          },
        },
      },
      {
        id: '00000204-0000-4000-8001-000000000000',
        message_group_id: '00000080-0000-4000-8001-000000000000',
        kind: 'tool_call',
        tool_name: 'empty-analyst',
        parent_agent_name: 'empty-analyst',
        parent_agent_call_id: 'fo1_c',
        started_at: AT,
        finished_at: AT,
        attrs: {
          metadata: {
            toolkit_type: 'application',
            agent_type: 'application',
            parent_agent_path: [{ name: 'empty-analyst', call_id: 'fo1_c', sibling_ordinal: 3 }],
          },
        },
      },
      {
        id: '00000205-0000-4000-8001-000000000000',
        message_group_id: '00000080-0000-4000-8001-000000000000',
        kind: 'tool_call',
        tool_name: 'reverse',
        parent_agent_name: 'empty-analyst',
        parent_agent_call_id: 'fo1_c',
        started_at: AT,
        finished_at: AT,
        attrs: {
          metadata: {
            toolkit_type: 'mcp',
            parent_agent_path: [{ name: 'empty-analyst', call_id: 'fo1_c', sibling_ordinal: 3 }],
          },
        },
      },
    ];
    const msg: ChatMessage = {
      id: 'reloaded-1',
      role: 'assistant',
      name: 'Medallion',
      content: 'Done',
      createdAt: AT,
      isPipeline: true,
      toolActions: buildActionsFromRows(restoredSteps, '00000080-0000-4000-8001-000000000000'),
    };

    const runs = buildTranscriptRuns([msg], { isPipelineConversation: true });
    const analyst = runs.find((r) => r.name === 'saved-analyst');
    const codeBranch = runs.find((r) => r.name === 'empty-code-branch');
    const emptyAnalyst = runs.find((r) => r.name === 'empty-analyst');
    expect(analyst?.brief).toBe('');
    expect(analyst?.briefTraceStep).toEqual({ traceStepId: '00000202-0000-4000-8001-000000000000', traceMessageGroupId: '00000080-0000-4000-8001-000000000000' });
    expect(codeBranch?.brief).toBe('');
    expect(codeBranch?.briefTraceStep).toBeUndefined();
    expect(emptyAnalyst?.briefTraceStep).toEqual({ traceStepId: '00000204-0000-4000-8001-000000000000', traceMessageGroupId: '00000080-0000-4000-8001-000000000000' });

    const loader = vi.fn<TraceStepLoader>(async (stepId) => {
      if (stepId === '00000202-0000-4000-8001-000000000000') return { toolInputs: { task: '<script>x</script>Inspect Gold table' }, output: '' };
      if (stepId === '00000203-0000-4000-8001-000000000000') return { toolInputs: { code_arg: 'must-not-become-brief' }, output: '{"out":1}' };
      if (stepId === '00000205-0000-4000-8001-000000000000') return { toolInputs: { text: 'mcp-arg' }, output: 'gra-pcm' };
      return { toolInputs: {}, output: '' };
    });

    const analystView = renderWithTheme(
      <TraceStepDetailContext value={loader}>
        <TranscriptViewerProvider runs={runs}>
          <OpenRunOnMount runId={analyst!.id} />
        </TranscriptViewerProvider>
      </TraceStepDetailContext>,
    );

    const toggle = await within(analystView.container).findByTestId('chat-transcript-task-brief-toggle');
    expect(loader).toHaveBeenCalledWith('00000202-0000-4000-8001-000000000000', '00000080-0000-4000-8001-000000000000');
    await user.click(toggle);
    const body = within(analystView.container).getByTestId('chat-transcript-task-brief-body');
    expect(body).toHaveTextContent('<script>x</script>Inspect Gold table');
    expect(body.querySelector('script')).toBeNull();
    analystView.unmount();

    loader.mockClear();
    const emptyAnalystView = renderWithTheme(
      <TraceStepDetailContext value={loader}>
        <TranscriptViewerProvider runs={runs}>
          <OpenRunOnMount runId={emptyAnalyst!.id} />
        </TranscriptViewerProvider>
      </TraceStepDetailContext>,
    );
    await within(emptyAnalystView.container).findByText('reverse');
    expect(loader).toHaveBeenCalledWith('00000204-0000-4000-8001-000000000000', '00000080-0000-4000-8001-000000000000');
    expect(loader).not.toHaveBeenCalledWith('00000205-0000-4000-8001-000000000000', '00000080-0000-4000-8001-000000000000');
    expect(within(emptyAnalystView.container).queryByTestId('chat-transcript-task-brief-toggle')).toBeNull();
    emptyAnalystView.unmount();

    loader.mockClear();
    const codeView = renderWithTheme(
      <TraceStepDetailContext value={loader}>
        <TranscriptViewerProvider runs={runs}>
          <OpenRunOnMount runId={codeBranch!.id} />
        </TranscriptViewerProvider>
      </TraceStepDetailContext>,
    );
    expect(within(codeView.container).getByTestId('chat-code-node-row')).toHaveTextContent('Code node: empty-code-branch');
    expect(within(codeView.container).getByTestId('chat-code-node-row')).toHaveTextContent('javascript');
    // CodeNodeRow fetches 203 for its own code_result_v1 output preview; TranscriptTaskBrief must NOT mount a brief toggle.
    await within(codeView.container).findByText(/"out": 1/);
    expect(within(codeView.container).queryByTestId('chat-transcript-task-brief-toggle')).toBeNull();
    expect(screen.queryByTestId('chat-code-node-row')).not.toBeNull();
  });
});
