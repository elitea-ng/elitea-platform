import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { buildToolActions, type ToolActionDraft } from '@/entities/message/lib/toolActions';
import { groupTraceStepsByMessageGroup } from '@/entities/message/lib/traceSteps';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';
import { http, HttpResponse } from 'msw';

import { applyChatStreamFrame } from '../../lib/chatStreamReducer';
import { groupCodeNodeActions } from '../../lib/codeNodeGrouping';
import { buildPipelineTimelineItems } from '../../lib/pipelineTimelineItems';
import type { SubAgentGroupable } from '../../lib/subAgentGrouping';
import { TraceStepDetailProvider } from '../../model/traceStepDetail';
import { ApplicationAnswerThinking } from './ApplicationAnswerThinking';
import { StaticPauseCard } from './StaticPauseCard';

const AT = '2026-12-08T10:00:00Z';

describe('V4 pipeline node rows, collapsed Code nodes, and StaticPauseCard header', () => {
  it('folds code_lifecycle_v1 phases + code_result_v1 + code_debug_v1 into ONE CodeNodeRow without mutating raw reducer actions', async () => {
    const user = userEvent.setup();
    const rawActions: ToolActionDraft[] = [
      {
        id: 'phase-prep',
        type: 'tool',
        name: 'calc_metrics / preparation',
        status: 'complete',
        created_at: AT,
        ended_at: AT,
        timestamp: AT,
        toolMeta: {
          node_type: 'code',
          language: 'python',
          code_lifecycle_v1: { schema: 'code_lifecycle_v1', node_id: 'calc_metrics', phase: 'preparation', status: 'completed', duration_ms: 120 },
        },
      },
      {
        id: 'phase-hyd',
        type: 'tool',
        name: 'calc_metrics / hydration',
        status: 'complete',
        created_at: AT,
        ended_at: AT,
        timestamp: AT,
        toolMeta: {
          node_type: 'code',
          language: 'python',
          code_lifecycle_v1: { schema: 'code_lifecycle_v1', node_id: 'calc_metrics', phase: 'hydration', status: 'completed', duration_ms: 80 },
        },
      },
      {
        id: 'phase-exec',
        type: 'tool',
        name: 'calc_metrics / execution',
        status: 'complete',
        created_at: AT,
        ended_at: AT,
        timestamp: AT,
        toolOutputs: null,
        toolMeta: {
          node_type: 'code',
          language: 'python',
          code_lifecycle_v1: { schema: 'code_lifecycle_v1', node_id: 'calc_metrics', phase: 'execution', status: 'completed', duration_ms: 300, stdout: 'hello stdout' },
          code_result_v1: { schema: 'code_result_v1', node_id: 'calc_metrics', ok: true, result: { total: 42 } },
          code_debug_v1: { schema: 'code_debug_v1', artifact_id: 'dbg-1', filename: 'debug.tar.gz', status: 'uploaded' },
        },
      },
    ];

    const snapshotLen = rawActions.length;
    const grouped = groupCodeNodeActions(rawActions);
    expect(rawActions).toHaveLength(snapshotLen);
    expect(grouped.groupedByFirstAction.size).toBe(1);
    const group = grouped.groupedByFirstAction.get(rawActions[0]!)!;
    expect(group.phases.map((p) => p.phase)).toEqual(['preparation', 'hydration', 'execution']);
    expect(group.totalDurationMs).toBe(500);

    renderWithTheme(
      <ApplicationAnswerThinking actions={rawActions as unknown as SubAgentGroupable[]} />,
    );
    await user.click(screen.getByRole('button', { name: /Worked for/ }));

    const rows = screen.getAllByTestId('chat-code-node-row');
    expect(rows).toHaveLength(1);
    expect(rows[0]).toHaveTextContent('Code node: calc_metrics');
    expect(rows[0]).toHaveTextContent('python');
    expect(rows[0]).toHaveTextContent('500ms');
    expect(rows[0]).toHaveTextContent('Complete');
    expect(rows[0]).toHaveTextContent('"total": 42');

    // View details opens ToolModal with CodePhasesBreakdown + ToolModal panes + CodeDebugArtifact
    await user.click(within(rows[0]!).getByTestId('chat-code-node-view-details'));
    const dialog = await screen.findByRole('dialog');
    expect(within(dialog).getByTestId('tool-modal-code-phases')).toHaveTextContent('preparation');
    expect(within(dialog).getByTestId('tool-modal-code-phases')).toHaveTextContent('hydration');
    expect(within(dialog).getByTestId('tool-modal-code-phases')).toHaveTextContent('execution');
    expect(within(dialog).getByTestId('tool-modal-pane-input')).toBeInTheDocument();
    expect(within(dialog).getByTestId('tool-modal-pane-output')).toBeInTheDocument();
  });

  it('handles missing code_result_v1 + null output gracefully and renders inline [phase] failure errors', async () => {
    const user = userEvent.setup();
    const actions: ToolActionDraft[] = [
      {
        id: 'fail-exec',
        type: 'tool',
        name: 'broken_script / hydration',
        status: 'error',
        isError: true,
        created_at: AT,
        ended_at: AT,
        timestamp: AT,
        toolOutputs: null,
        toolMeta: {
          node_type: 'code',
          language: 'javascript',
          code_lifecycle_v1: {
            schema: 'code_lifecycle_v1',
            node_id: 'broken_script',
            phase: 'hydration',
            status: 'failed',
            error: 'Missing npm package leftpad',
          },
        },
      },
    ];

    renderWithTheme(<ApplicationAnswerThinking actions={actions as unknown as SubAgentGroupable[]} />);
    await user.click(screen.getByRole('button', { name: /Worked for/ }));

    const row = screen.getByTestId('chat-code-node-row');
    expect(row).toHaveTextContent('Failed');
    expect(screen.getByTestId('chat-code-node-error')).toHaveTextContent('[hydration] Missing npm package leftpad');
  });

  it('renders LLMNode, Router, standalone Transform, and collapses 2+ adjacent Transforms (including Aggregate) in place', async () => {
    const user = userEvent.setup();
    const actions: ToolActionDraft[] = [
      {
        id: 'llm-1',
        type: 'llm',
        name: 'DraftPlan',
        status: 'complete',
        thinking: 'Considering edge cases...',
        created_at: AT,
        ended_at: AT,
        timestamp: AT,
        toolMeta: { pipeline_node_v1: { node_type: 'llm', node_id: 'DraftPlan', model_name: 'gpt-4.1', state_delta: '+1 key' } },
      },
      {
        id: 'rt-1',
        type: 'tool',
        name: 'CheckConfidence',
        status: 'complete',
        created_at: AT,
        ended_at: AT,
        timestamp: AT,
        toolMeta: { pipeline_node_v1: { node_type: 'router', node_id: 'CheckConfidence', target: 'TransformA' } },
      },
      {
        id: 'tr-single',
        type: 'tool',
        name: 'SingleModifier',
        status: 'complete',
        created_at: AT,
        ended_at: AT,
        timestamp: AT,
        toolMeta: { pipeline_node_v1: { node_type: 'state_modifier', node_id: 'SingleModifier', state_delta: '+1 key' } },
      },
      {
        id: 'sep-llm',
        type: 'llm',
        name: 'Verify',
        status: 'complete',
        created_at: AT,
        ended_at: AT,
        timestamp: AT,
        toolMeta: { pipeline_node_v1: { node_type: 'llm', node_id: 'Verify' } },
      },
      {
        id: 'tr-1',
        type: 'tool',
        name: 'SplitItems',
        status: 'complete',
        created_at: AT,
        ended_at: AT,
        timestamp: AT,
        toolMeta: { pipeline_node_v1: { node_type: 'split_out', node_id: 'SplitItems' } },
      },
      {
        id: 'tr-2',
        type: 'tool',
        name: 'CollectResults',
        status: 'complete',
        created_at: AT,
        ended_at: AT,
        timestamp: AT,
        toolMeta: { pipeline_node_v1: { node_type: 'aggregate', node_id: 'CollectResults', state_delta: '+2 keys' } },
      },
    ];

    const timeline = buildPipelineTimelineItems(actions);
    expect(timeline.map((t) => t.kind)).toEqual(['llm_node', 'router_node', 'transform_node', 'llm_node', 'transform_group']);

    renderWithTheme(<ApplicationAnswerThinking actions={actions as unknown as SubAgentGroupable[]} />);
    await user.click(screen.getByRole('button', { name: /Worked for/ }));

    expect(screen.getAllByTestId('chat-pipeline-llm-node')).toHaveLength(2);
    expect(screen.getByTestId('chat-pipeline-router-row')).toHaveTextContent(/Routed:\s*CheckConfidence → TransformA/);
    expect(screen.getByTestId('chat-pipeline-transform-row')).toHaveTextContent('StateModifier');
    expect(screen.getByTestId('chat-pipeline-transform-group')).toHaveTextContent('Transforms (2 steps)');
    expect(screen.getByTestId('chat-pipeline-transform-group')).toHaveTextContent('Aggregate');
    expect(screen.queryByTestId('chat-fanout-map-group')).toBeNull();
  });

  it('wires StaticPauseCard nodeName header while preserving all 4 static pause testids', () => {
    const onContinue = vi.fn();
    renderWithTheme(
      <StaticPauseCard
        nodeName="review_gate"
        message="Confirm deploy?"
        guidance="Press Continue to resume."
        onContinue={onContinue}
      />,
    );

    const panel = screen.getByTestId('chat-static-pause-panel');
    expect(panel).toHaveTextContent('Printer: review_gate');
    expect(panel).toHaveTextContent('HITL pause');
    expect(screen.getByTestId('chat-static-pause-content').textContent).toBe('Confirm deploy?');
    expect(screen.getByTestId('chat-static-pause-guidance').textContent).toBe('Press Continue to resume.');
    expect(screen.getByTestId('chat-static-pause-continue-button')).toBeEnabled();
  });

  it('supports Wave 5B code_result_v1 failures, finish_reason=error, F5 lazy Code preview fetch, node_type=llm reload, and hides pipeline_state rows', async () => {
    const user = userEvent.setup();
    // 1) Live finish_reason='error' + Wave 5B code_result_v1 phase_error & phase_timings_ms + stdout truncation
    const failedLive = applyChatStreamFrame(
      [{ id: 'm-err', role: 'assistant', name: 'Pipe', content: '', createdAt: AT, isStreaming: true }],
      {
        type: 'agent_tool_end',
        message_id: 'm-err',
        content: null,
        response_metadata: {
          tool_run_id: 'code-res-1',
          tool_name: 'RunScript',
          finish_reason: 'error',
          metadata: {
            node_type: 'code',
            code_lifecycle_v1: { node_id: 'RunScript', phase: 'execution', status: 'failed', stdout: 'x'.repeat(9000) },
            code_result_v1: {
              revision: 1,
              node_id: 'RunScript',
              language: 'python',
              status: 'failed',
              phase_timings_ms: { execution: 250 },
              phase_error: { phase: 'execution', code: 'CODE_ERR', message: 'ZeroDivisionError' },
            },
          },
        },
      },
    );
    const liveGroup = Array.from(groupCodeNodeActions(failedLive[0]?.toolActions as unknown as ToolActionDraft[]).groupedByFirstAction.values())[0]!;
    expect(liveGroup.status).toBe('failed');
    expect(liveGroup.errorMessage).toBe('[execution] ZeroDivisionError');
    expect(liveGroup.durationLabel).toBe('250ms');

    // 2) Reloaded thinking_step (node_type: 'llm') -> PipelineLlmNodeRow; node_type: 'pipeline_state' -> filtered out;
    //    reloaded Code node lazily hydrates resultPreview from trace detail without overwriting toolOutputs with errorMessage
    configureGeneratedClient({ baseUrl: '/api/v2' });
    server.use(
      http.get('*/elitea_core/message_trace/prompt_lib/00000007-0000-4000-8001-000000000000/00000201-0000-4000-8001-000000000000', () =>
        HttpResponse.json({ id: '00000201-0000-4000-8001-000000000000', message_group_id: '00000009-0000-4000-8001-000000000000', kind: 'thinking_step', tool_inputs: null, tool_output: null, text: 'Final plan', thinking: 'Deep reasoning' }),
      ),
      http.get('*/elitea_core/message_trace/prompt_lib/00000007-0000-4000-8001-000000000000/00000202-0000-4000-8001-000000000000', () =>
        HttpResponse.json({ id: '00000202-0000-4000-8001-000000000000', message_group_id: '00000009-0000-4000-8001-000000000000', kind: 'tool_call', tool_inputs: { code: '1+1' }, tool_output: '{"answer":2}', text: null, thinking: null }),
      ),
    );
    const grouped = groupTraceStepsByMessageGroup([
      {
        id: '00000201-0000-4000-8001-000000000000',
        message_group_id: '00000009-0000-4000-8001-000000000000',
        kind: 'thinking_step',
        model_name: 'gpt-4.1',
        started_at: AT,
        finished_at: AT,
        attrs: { has_thinking: true, response_metadata: { metadata: { node_type: 'llm', langgraph_node: 'PlanNode' } } },
      },
      {
        id: '00000202-0000-4000-8001-000000000000',
        message_group_id: '00000009-0000-4000-8001-000000000000',
        kind: 'tool_call',
        tool_name: 'Calc',
        started_at: AT,
        finished_at: AT,
        attrs: { node_type: 'code', code_result_v1: { revision: 1, node_id: 'Calc', language: 'python', status: 'completed', output_keys: ['answer'] } },
      },
      {
        id: '00000203-0000-4000-8001-000000000000',
        message_group_id: '00000009-0000-4000-8001-000000000000',
        kind: 'tool_call',
        tool_name: 'Pipe / state',
        started_at: AT,
        finished_at: AT,
        attrs: { node_type: 'pipeline_state', pipeline_state_v1: { revision: 1, keys: ['answer'], internal_keys: [], truncated: false } },
      },
      {
        id: '00000204-0000-4000-8001-000000000000',
        message_group_id: '00000009-0000-4000-8001-000000000000',
        kind: 'tool_call',
        tool_name: 'ParallelContainer',
        started_at: AT,
        finished_at: AT,
        attrs: { node_type: 'parallel', fanout_summary_v1: { kind: 'parallel', node: 'ParallelContainer', total: 2, completed: 2 } },
      },
    ]);
    const actions = buildToolActions(grouped.get('00000009-0000-4000-8001-000000000000')!.thinkingSteps, grouped.get('00000009-0000-4000-8001-000000000000')!.toolCalls, AT, undefined, undefined);
    const lazyClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    renderWithTheme(
      <QueryClientProvider client={lazyClient}>
        <TraceStepDetailProvider projectId={'00000007-0000-4000-8001-000000000000'}>
          <ApplicationAnswerThinking actions={actions as unknown as SubAgentGroupable[]} />
        </TraceStepDetailProvider>
      </QueryClientProvider>,
    );
    await user.click(screen.getByRole('button', { name: /Worked for/ }));
    const llmNode = screen.getByTestId('chat-pipeline-llm-node');
    expect(llmNode).toHaveTextContent('LLM node: PlanNode');
    expect(llmNode).toHaveTextContent('gpt-4.1');
    expect(within(llmNode).getByTestId('chat-thought-burst')).toBeVisible();
    expect(within(llmNode).getByTestId('chat-pipeline-llm-view-details')).toBeVisible();
    await user.click(within(within(llmNode).getByTestId('chat-thought-burst')).getByRole('button'));
    await waitFor(() => expect(within(llmNode).getByTestId('chat-thought-burst')).toHaveTextContent('Deep reasoning'));
    expect(screen.queryByText('Pipe / state')).toBeNull();
    expect(screen.queryByText('ParallelContainer')).toBeNull();
    expect(screen.queryByTestId('chat-fanout-map-group')).toBeNull();
    await waitFor(() => expect(screen.getByTestId('chat-code-node-preview')).toHaveTextContent('"answer": 2'));
    resetGeneratedClient();
  });

  it('renders live AgentLlmEnd structured-output LLM nodes (empty text/thinking) as LLM node instead of Thought burst', async () => {
    const user = userEvent.setup();
    const afterLlmEnd = applyChatStreamFrame(
      [{ id: 'm-llm-live', role: 'assistant', name: 'admin@centry.user', authorName: 'Support Pipeline', content: '', createdAt: AT, isStreaming: true }],
      {
        type: 'agent_llm_end',
        message_id: 'm-llm-live',
        response_metadata: {
          tool_run_id: 'llm-classify-1',
          thinking_steps: [
            {
              tool_run_id: 'llm-classify-1',
              text: '',
              thinking: '',
              timestamp_finish: AT,
              message: {
                response_metadata: {
                  model_name: 'global.anthropic.claude-haiku-5-5',
                  tool_name: 'classify_ticket',
                  metadata: { node_type: 'llm', langgraph_node: 'classify_ticket', original_name: 'classify_ticket' },
                },
              },
            },
          ],
        },
      },
    );
    const actions = (afterLlmEnd[0]?.toolActions ?? []) as unknown as ToolActionDraft[];
    expect(actions).toHaveLength(1);
    expect(actions[0]?.type).toBe('llm');
    expect(actions[0]?.toolMeta).toMatchObject({ node_type: 'llm', ls_model_name: 'global.anthropic.claude-haiku-5-5', langgraph_node: 'classify_ticket' });

    renderWithTheme(<ApplicationAnswerThinking actions={actions as unknown as SubAgentGroupable[]} />);
    await user.click(screen.getByRole('button', { name: /Worked for/ }));
    const llmRow = screen.getByTestId('chat-pipeline-llm-node');
    expect(llmRow).toHaveTextContent('LLM node: classify_ticket');
    expect(llmRow).toHaveTextContent('global.anthropic.claude-haiku-5-5');
    expect(screen.queryByTestId('chat-thought-burst')).toBeNull();
  });

  it('filters unnamed empty synthetic LLM envelopes, renders Printer V4 rows (Paused for reply / Printed), and hides child self-wrappers when inner steps exist', async () => {
    const user = userEvent.setup();
    const actions: ToolActionDraft[] = [
      {
        id: 'synth-empty-llm',
        type: 'llm',
        name: 'Thinking step',
        status: 'complete',
        created_at: AT,
        ended_at: AT,
        timestamp: AT,
        hasThinking: false,
        thinking: '',
        content: '',
        toolMeta: { node_type: 'llm', ls_model_name: 'global.anthropic.claude-haiku-5-5' },
      },
      {
        id: 'printer-paused',
        type: 'tool',
        name: 'steward_review',
        status: 'complete',
        created_at: AT,
        ended_at: AT,
        timestamp: AT,
        toolOutputs: 'Approve silver promotion?',
        toolMeta: { node_type: 'printer', pipeline_node_v1: { node_type: 'printer', node_id: 'steward_review', target_node: 'executive_summary', duration_ms: 42 } },
      },
      {
        id: 'printer-final',
        type: 'tool',
        name: 'final_printer',
        status: 'complete',
        created_at: AT,
        ended_at: AT,
        timestamp: AT,
        toolMeta: { node_type: 'printer', pipeline_node_v1: { node_type: 'printer', node_id: 'final_printer', target_node: 'END', duration_ms: 15 } },
      },
    ];
    expect(buildPipelineTimelineItems(actions).map((t) => t.kind)).toEqual(['action', 'printer_terminal', 'printer_terminal']);

    renderWithTheme(<ApplicationAnswerThinking actions={actions as unknown as SubAgentGroupable[]} />);
    await user.click(screen.getByRole('button', { name: /Worked for/ }));
    expect(screen.queryByTestId('chat-pipeline-llm-node')).toBeNull();
    const printerRows = screen.getAllByTestId('chat-pipeline-printer-row');
    expect(printerRows).toHaveLength(2);
    expect(printerRows[0]).toHaveTextContent(/Printer:\s*steward_review/);
    expect(printerRows[0]).toHaveTextContent('Paused for reply');
    expect(printerRows[1]).toHaveTextContent(/Printer:\s*final_printer/);
    expect(printerRows[1]).toHaveTextContent('Printed');

    // Child timeline hides redundant fanout-member + self-wrapper when inner steps exist, keeps fallback when none exist
    const childWithInner: ToolActionDraft[] = [
      { id: 'fanout-member:fo1', type: 'map', name: 'SilverWorker', status: 'complete', created_at: AT, ended_at: AT, timestamp: AT, toolMeta: { node_type: 'fanout_member', fanout_v1: { kind: 'map', node: 'silver_map' } } },
      { id: 'self-wrap', type: 'tool', name: 'SilverWorker', original_name: 'SilverWorker', status: 'complete', created_at: AT, ended_at: AT, timestamp: AT, toolMeta: { toolkit_type: 'pipeline' } },
      { id: 'inner-code', type: 'tool', name: 'clean_batch', status: 'complete', created_at: AT, ended_at: AT, timestamp: AT, toolMeta: { node_type: 'code', code_result_v1: { node_id: 'clean_batch', ok: true, result: { rows: 3 } } } },
    ];
    expect(buildPipelineTimelineItems(childWithInner, { ownerRunName: 'SilverWorker' }).map((x) => x.kind)).toEqual(['code_node']);

    const childOnlyWrapper = childWithInner.slice(0, 2);
    expect(buildPipelineTimelineItems(childOnlyWrapper, { ownerRunName: 'SilverWorker' }).map((x) => x.kind)).toEqual(['action', 'action']);
  });
});
