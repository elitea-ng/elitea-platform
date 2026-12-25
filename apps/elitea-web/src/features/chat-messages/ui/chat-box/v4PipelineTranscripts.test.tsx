import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { useEffect } from 'react';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';
import { http, HttpResponse } from 'msw';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { buildToolActions } from '@/entities/message/lib/toolActions';
import { groupTraceStepsByMessageGroup, type TraceStepRow } from '@/entities/message/lib/traceSteps';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';
import { server } from '@/test/setup';

import type { ChatMessage } from '../../lib/convertMessagesToChatHistory.types';
import { buildChildrenByParent, buildBranchPlan } from '../../lib/executionTreeGrouping';
import type { SubAgentGroupable } from '../../lib/subAgentGrouping';
import { buildTranscriptRuns, type ExecutionRunNode } from '../../lib/transcriptRuns';
import { AnswerContent } from './AnswerContent';
import { ApplicationAnswerThinking } from './ApplicationAnswerThinking';
import { ChatMessageList } from './ChatMessageList';
import { ExecutionTreeRail } from './ExecutionTreeRail';
import { PipelineStateTree } from './PipelineStateTree';
import { TranscriptViewerProvider, useTranscriptViewer } from '../../model/transcriptViewerContext';

const AT = '2026-12-08T10:00:00Z';

describe('V4 Pipeline State Tree, Pure JSON Answer, MapReduceCard, Execution Tree, and Zero-Steering Viewer', () => {
  it('renders PipelineStateTree with Tree | Raw JSON, hidden internal keys by default, and Copy JSON', async () => {
    const user = userEvent.setup();
    renderWithTheme(
      <PipelineStateTree
        state={{ report: { score: 99 }, __graph_meta: 'internal', messages: ['m1'], _pipeline_blocked: false }}
        writers={{ report: 'ScorerNode' }}
      />,
    );

    expect(screen.getByTestId('chat-pipeline-state-tree')).toHaveTextContent('report');
    expect(screen.getByTestId('chat-pipeline-state-tree')).toHaveTextContent('writer: ScorerNode');
    expect(screen.queryByText('__graph_meta')).toBeNull();
    expect(screen.queryByText('messages')).toBeNull();

    await user.click(screen.getByTestId('chat-pipeline-state-toggle-internal'));
    expect(screen.getByTestId('chat-pipeline-state-tree')).toHaveTextContent('__graph_meta');

    await user.click(screen.getByTestId('chat-pipeline-state-mode-raw'));
    expect(screen.getByTestId('chat-pipeline-state-raw-json')).toHaveTextContent('"score": 99');
    expect(screen.getByTestId('chat-pipeline-state-copy')).toBeEnabled();
  });

  it('uses PipelineJsonAnswerCard for pure-JSON pipeline answers and Final state bar for prose pipeline answers while leaving normal Markdown intact', async () => {
    const user = userEvent.setup();
    const { rerender } = renderWithTheme(
      <AnswerContent
        content='{"status":"ok","count":3}'
        items={[]}
        messageGroupUuid="g1"
        pipeline={{ isPipeline: true, state: { status: 'ok', count: 3, __sys: 1 }, writers: { status: 'Finalizer' } }}
      />,
    );
    expect(screen.getByTestId('chat-pipeline-json-answer')).toBeVisible();
    expect(screen.getByTestId('chat-pipeline-state-tree')).toHaveTextContent('Finalizer');

    rerender(
      <AnswerContent
        content={'Hello **world**'}
        items={[]}
        messageGroupUuid="g1"
        pipeline={{ isPipeline: true, state: { result: 'done' }, writers: { result: 'Printer' } }}
      />,
    );
    expect(screen.queryByTestId('chat-pipeline-json-answer')).toBeNull();
    expect(screen.getByText('world')).toBeVisible();
    const finalBar = screen.getByTestId('chat-pipeline-final-state');
    expect(finalBar).toHaveTextContent('Final state (1 keys)');
    await user.click(within(finalBar).getByText(/Final state/));
    expect(within(finalBar).getByTestId('chat-pipeline-state-tree')).toHaveTextContent('done');

    rerender(<AnswerContent content={'Plain markdown reply'} items={[]} messageGroupUuid="g1" />);
    expect(screen.queryByTestId('chat-pipeline-json-answer')).toBeNull();
    expect(screen.queryByTestId('chat-pipeline-final-state-bar')).toBeNull();
  });

  it('renders unified Map -> Reduce card with Sequential mode, Remaining counter, Reduce footer, and worker transcript open', async () => {
    const user = userEvent.setup();
    const msg: ChatMessage = {
      id: 'msg-map',
      role: 'assistant',
      name: 'BatchPipeline',
      content: 'Done',
      createdAt: AT,
      isPipeline: true,
      isStreaming: true,
      toolActions: [
        {
          id: 'w1',
          type: 'tool',
          name: 'ProcessRow',
          original_name: 'ProcessRow',
          status: 'complete',
          parent_agent_call_id: 'call-w1',
          sibling_ordinal: 1,
          created_at: AT,
          timestamp: AT,
          toolMeta: {
            toolkit_type: 'application',
            fanout_v1: { kind: 'map', node: 'batch_rows', mode: 'sequential', ordinal: 1, total: 3, join: 'append', destination: 'rows', on_error: 'skip' },
          },
        },
        {
          id: 'w2',
          type: 'tool',
          name: 'ProcessRow',
          original_name: 'ProcessRow',
          status: 'processing',
          parent_agent_call_id: 'call-w2',
          sibling_ordinal: 2,
          created_at: AT,
          timestamp: AT,
          toolMeta: {
            toolkit_type: 'application',
            fanout_v1: { kind: 'map', node: 'batch_rows', mode: 'sequential', ordinal: 2, total: 3 },
          },
        },
      ] as unknown as ChatMessage['toolActions'],
    };

    const runs = buildTranscriptRuns([msg], { isPipelineConversation: true });
    renderWithTheme(
      <TranscriptViewerProvider runs={runs}>
        <ApplicationAnswerThinking isStreaming actions={(msg.toolActions ?? []) as unknown as SubAgentGroupable[]} />
      </TranscriptViewerProvider>,
    );
    await user.click(screen.getByRole('button', { name: /Worked for/ }));

    const card = screen.getByTestId('chat-fanout-map-group');
    expect(card).toHaveTextContent('Sequential');
    expect(card).toHaveTextContent('1 / 3 items');
    expect(within(card).getByTestId('chat-fanout-map-counter-remaining')).toHaveTextContent('Remaining (1)');
    expect(within(card).getByTestId('chat-fanout-reduce-footer')).toHaveTextContent('join: append');
    expect(within(card).getByTestId('chat-fanout-reduce-footer')).toHaveTextContent('destination: rows');
    expect(within(card).getByTestId('chat-fanout-reduce-footer')).toHaveTextContent('on_error: skip');
  });

  it('enforces V4 execution tree depth grouping (Show N completed toggle + Map summary row) and zero-steering tabs + inline guardrails', async () => {
    const user = userEvent.setup();
    const runs: ExecutionRunNode[] = [
      {
        id: 'pipeline:m1',
        parentId: null,
        tier: 0,
        name: 'DeployPipeline',
        kindLabel: 'Pipeline',
        isTemporary: false,
        dagCacheHit: false,
        isPipeline: true,
        inPipelineSubtree: true,
        status: 'needs_you',
        duration: '2s',
        stepsCount: 1,
        brief: 'Deploy pipeline',
        messageId: 'm1',
        guardrailsCount: 1,
        steerable: false,
        steps: [],
        pipelineState: { env: 'prod', __internal: true },
        pipelineStateWriters: { env: 'InitNode' },
        pendingInterrupts: [{ interrupt_id: 'int-root', message: 'Approve prod deploy?', available_actions: ['approve', 'reject'] }],
      },
      {
        id: 't1',
        parentId: 'pipeline:m1',
        tier: 1,
        name: 'StageRunner',
        kindLabel: 'Saved Pipeline',
        isTemporary: false,
        dagCacheHit: false,
        isPipeline: true,
        inPipelineSubtree: true,
        status: 'completed',
        duration: '1s',
        stepsCount: 0,
        brief: 'Stage',
        messageId: 'm1',
        guardrailsCount: 0,
        steerable: false,
        steps: [],
      },
      {
        id: 't2-done',
        parentId: 't1',
        tier: 2,
        name: 'DoneLeaf',
        kindLabel: 'Subagent',
        isTemporary: false,
        dagCacheHit: false,
        isPipeline: false,
        inPipelineSubtree: true,
        status: 'completed',
        duration: '1s',
        stepsCount: 0,
        brief: 'Done',
        messageId: 'm1',
        guardrailsCount: 0,
        steerable: false,
        steps: [],
      },
      {
        id: 'map-1',
        parentId: 'pipeline:m1',
        tier: 1,
        name: 'BatchWorker',
        kindLabel: 'Map Worker',
        isTemporary: false,
        dagCacheHit: false,
        isPipeline: false,
        inPipelineSubtree: true,
        mapGroupKey: 'batch:1',
        status: 'completed',
        duration: '1s',
        stepsCount: 0,
        brief: 'w1',
        messageId: 'm1',
        guardrailsCount: 0,
        steerable: false,
        steps: [],
      },
    ];

    const byId = new Map(runs.map((r) => [r.id, r]));
    const childrenByParent = buildChildrenByParent(runs);
    const t1Plan = buildBranchPlan('t1', childrenByParent, byId, 'pipeline:m1', new Map());
    expect(t1Plan.hiddenCompletedRuns.map((r) => r.id)).toEqual(['t2-done']);

    const msg: ChatMessage = {
      id: 'm1',
      role: 'assistant',
      name: 'DeployPipeline',
      content: 'Waiting on approval.',
      createdAt: AT,
      isPipeline: true,
      isStreaming: true,
      pipelineState: { env: 'prod', __internal: true },
      pipelineStateWriters: { env: 'InitNode' },
      hitlInterrupts: [{ interrupt_id: 'int-root', message: 'Approve prod deploy?', available_actions: ['approve', 'reject'] }] as unknown as ChatMessage['hitlInterrupts'],
    };
    const onStopRun = vi.fn();
    const onHitlResume = vi.fn();
    renderWithTheme(
      <ChatMessageList
        chatHistory={[msg]}
        isStreaming
        projectId={'00000007-0000-4000-8001-000000000000'}
        continuation={{ onHitlResume }}
        steering={{ enabled: true, isPipeline: true, onStopRun }}
      />,
    );

    await user.click(screen.getByTestId('chat-runs-toggle-btn'));
    const viewer = screen.getByTestId('chat-transcript-viewer');
    expect(within(viewer).queryByTestId('chat-transcript-steer-footer')).toBeNull();
    expect(within(viewer).queryByRole('button', { name: 'Steer' })).toBeNull();
    expect(within(viewer).getByTestId('chat-pipeline-control-strip')).toHaveTextContent('Pipeline execution · steering disabled');
    expect(within(viewer).getByTestId('chat-transcript-inline-guardrails')).toHaveTextContent('Approve prod deploy?');

    // Accessible tablist without aria-controls, keyboard navigable
    const tabExec = within(viewer).getByTestId('chat-pipeline-tab-execution');
    const tabState = within(viewer).getByTestId('chat-pipeline-tab-state');
    expect(tabExec.getAttribute('aria-controls')).toBeNull();
    expect(tabState).toHaveTextContent('State (1)');
    tabExec.focus();
    await user.keyboard('{ArrowRight}');
    expect(tabState).toHaveAttribute('aria-selected', 'true');
    expect(within(viewer).getByTestId('chat-pipeline-state-tree')).toHaveTextContent('prod');

    // ExecutionTreeRail depth collapse + Map summary row check
    function OpenRailOnMount() {
      const viewer = useTranscriptViewer();
      useEffect(() => {
        viewer?.openPriorityRun();
      }, [viewer]);
      return <ExecutionTreeRail />;
    }
    const treeView = renderWithTheme(
      <TranscriptViewerProvider runs={runs}>
        <OpenRailOnMount />
      </TranscriptViewerProvider>,
    );
    const rail = within(treeView.container).getByTestId('chat-execution-tree-rail');
    expect(within(rail).getByTestId('chat-execution-tree-map-group')).toHaveTextContent('Map · BatchWorker (1/1)');
    expect(within(rail).queryByText('DoneLeaf')).toBeNull();
    await user.click(within(rail).getByTestId('chat-execution-tree-show-completed'));
    expect(within(rail).getByText('DoneLeaf')).toBeVisible();
  });

  it('enforces readOnly / hideHitlActions gating, pagination/proto safety, fanout_summary_v1 folding, and lazy State tab hydration', async () => {
    const user = userEvent.setup();
    // 1) Pagination > 50 rows + prototype safety in PipelineStateTree
    const bigState: Record<string, unknown> = Object.fromEntries(Array.from({ length: 55 }, (_, i) => [`key_${i}`, i]));
    Object.defineProperty(bigState, 'constructor', { value: 'safe-ctor', enumerable: true });
    renderWithTheme(<PipelineStateTree state={bigState} />);
    expect(screen.getAllByTestId('chat-pipeline-state-entry')).toHaveLength(50);
    await user.click(screen.getByTestId('chat-pipeline-state-show-more'));
    expect(screen.getAllByTestId('chat-pipeline-state-entry')).toHaveLength(56);
    expect(screen.getByTestId('chat-pipeline-state-tree')).toHaveTextContent('safe-ctor');

    // 2) readOnly / hideHitlActions strips HITL cards, StaticPauseCard, Stop run, and Steer inside ChatMessageList + Viewer
    const gatedMsg: ChatMessage = {
      id: 'm-ro',
      role: 'assistant',
      name: 'DeployPipeline',
      content: 'Paused',
      createdAt: AT,
      isPipeline: true,
      isStreaming: true,
      hitlInterrupts: [{ interrupt_id: 'int-ro', message: 'Approve?', available_actions: ['approve', 'reject'] }] as unknown as ChatMessage['hitlInterrupts'],
    };
    const roView = renderWithTheme(
      <ChatMessageList
        chatHistory={[gatedMsg]}
        isStreaming
        projectId={'00000007-0000-4000-8001-000000000000'}
        continuation={{ hideHitlActions: true, onHitlResume: vi.fn(), staticPause: { pause: { messageId: 'm-ro', nodeName: 'Gate' }, busy: false, onContinue: vi.fn() } as never }}
        steering={{ enabled: true, isPipeline: true, onStopRun: vi.fn() }}
      />,
    );
    expect(within(roView.container).queryByText('Approve?')).toBeNull();
    await user.click(within(roView.container).getByTestId('chat-runs-toggle-btn'));
    const viewer = within(roView.container).getByTestId('chat-transcript-viewer');
    expect(within(viewer).queryByTestId('chat-transcript-inline-guardrails')).toBeNull();
    expect(within(viewer).queryByTestId('chat-pipeline-stop-button')).toBeNull();

    // 3) F5 reload lazy State tab hydration + fanout_summary_v1 container folding with max_concurrency=1
    configureGeneratedClient({ baseUrl: '/api/v2' });
    server.use(
      http.get('*/elitea_core/message_trace/prompt_lib/00000007-0000-4000-8001-000000000000/00000808-0000-4000-8001-000000000000', () =>
        HttpResponse.json({ id: '00000808-0000-4000-8001-000000000000', message_group_id: '00000012-0000-4000-8001-000000000000', kind: 'tool_call', tool_inputs: {}, tool_output: '{"hydratedKey":"yes"}', text: null, thinking: null }),
      ),
    );
    const lazyMsg: ChatMessage = {
      id: 'm-lazy',
      role: 'assistant',
      name: 'BatchPipe',
      content: 'Running map',
      createdAt: AT,
      isPipeline: true,
      pipelineStateMeta: { keys: ['hydratedKey'], internalKeys: [], traceStepId: '00000808-0000-4000-8001-000000000000', traceMessageGroupId: '00000012-0000-4000-8001-000000000000' },
      toolActions: [
        {
          id: 'map-container-1',
          type: 'tool',
          name: 'MapContainer',
          status: 'complete',
          created_at: AT,
          timestamp: AT,
          toolMeta: { node_type: 'map', fanout_summary_v1: { kind: 'map', node: 'batch', max_concurrency: 1, total: 4, completed: 2, running: 1, remaining: 1, worker: 'RowWorker', on_error: 'continue' } },
        },
      ] as unknown as ChatMessage['toolActions'],
    };
    const lazyClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const lazyView = renderWithTheme(
      <QueryClientProvider client={lazyClient}>
        <ChatMessageList chatHistory={[lazyMsg]} projectId={'00000007-0000-4000-8001-000000000000'} steering={{ enabled: false, isPipeline: true }} />
      </QueryClientProvider>,
    );
    await user.click(within(lazyView.container).getByRole('button', { name: /Worked for/ }));
    const mapCard = within(lazyView.container).getByTestId('chat-fanout-map-group');
    expect(mapCard).toHaveTextContent('Sequential');
    expect(mapCard).toHaveTextContent('worker: RowWorker');
    expect(within(mapCard).getByTestId('chat-fanout-map-counter-remaining')).toHaveTextContent('Remaining (1)');
    expect(within(lazyView.container).queryByText('MapContainer')).toBeNull();
    await user.click(within(lazyView.container).getByTestId('chat-runs-toggle-btn'));
    const lazyViewer = within(lazyView.container).getByTestId('chat-transcript-viewer');
    await user.click(within(lazyViewer).getByTestId('chat-pipeline-tab-state'));
    await waitFor(() => expect(within(lazyViewer).getByTestId('chat-pipeline-state-tree')).toHaveTextContent('hydratedKey'));

    // 4) Viewer omits empty chat-transcript-steps-card when filtered rawActions only hold parallel fanout_summary_v1 / pipeline_state
    const emptyViewerMsg: ChatMessage = {
      id: 'm-empty-steps', role: 'assistant', name: 'ParallelPipe', content: 'Done', createdAt: AT, isPipeline: true,
      toolActions: [{ id: 'par-1', type: 'tool', name: 'ParSummary', status: 'complete', created_at: AT, timestamp: AT,
        toolMeta: { fanout_summary_v1: { kind: 'parallel', node: 'ParSummary', total: 2, completed: 2 } } }] as unknown as ChatMessage['toolActions'],
    };
    const emptyStepsView = renderWithTheme(
      <QueryClientProvider client={lazyClient}>
        <ChatMessageList chatHistory={[emptyViewerMsg]} projectId={'00000007-0000-4000-8001-000000000000'} steering={{ enabled: false, isPipeline: true }} />
      </QueryClientProvider>,
    );
    await user.click(within(emptyStepsView.container).getByTestId('chat-runs-toggle-btn'));
    expect(within(within(emptyStepsView.container).getByTestId('chat-transcript-viewer')).queryByTestId('chat-transcript-steps-card')).toBeNull();
    resetGeneratedClient();
  });

  it('reconstructs persisted fanout_member (map/parallel) rows on F5 reload and unifies split Map batches into one MapReduceCard', async () => {
    const user = userEvent.setup();
    const mapMemberRow = (id: string, callId: string, ord: number): TraceStepRow => ({
      id,
      message_group_id: '00000076-0000-4000-8001-000000000000',
      kind: 'tool_call',
      tool_name: 'SilverPipe',
      parent_agent_name: 'SilverPipe',
      parent_agent_call_id: callId,
      started_at: AT,
      finished_at: AT,
      attrs: {
        metadata: {
          toolkit_type: 'pipeline',
          node_type: 'fanout_member',
          parent_agent_path: [{ name: 'SilverPipe', call_id: callId, sibling_ordinal: ord }],
          sibling_ordinal: ord,
          fanout_v1: { activation: 'act-map-1', kind: 'map', member: `r${ord}`, node: 'silver_map', ordinal: ord, total: 3, join: 'collect', destination: 'silver_regions', max_concurrency: 2 },
        },
      },
    });
    const parallelMemberRow = (id: string, name: string, callId: string, ord: number): TraceStepRow => ({
      id,
      message_group_id: '00000076-0000-4000-8001-000000000000',
      kind: 'tool_call',
      tool_name: name,
      parent_agent_name: name,
      parent_agent_call_id: callId,
      started_at: AT,
      finished_at: AT,
      attrs: {
        metadata: {
          node_type: 'fanout_member',
          parent_agent_path: [{ name, call_id: callId, sibling_ordinal: ord }],
          sibling_ordinal: ord,
          fanout_v1: { activation: 'act-par-1', kind: 'parallel', member: name, node: 'gold_parallel', ordinal: ord, total: 2 },
        },
      },
    });
    const persistedRows: TraceStepRow[] = [
      mapMemberRow('00000001-0000-4000-8001-000000000000', 'fo1_1', 1),
      mapMemberRow('00000002-0000-4000-8001-000000000000', 'fo1_2', 2),
      { id: '00000009-0000-4000-8001-000000000000', message_group_id: '00000076-0000-4000-8001-000000000000', kind: 'tool_call', tool_name: 'mid_state', started_at: AT, finished_at: AT, attrs: { node_type: 'state_modifier', pipeline_node_v1: { node_type: 'state_modifier', node_id: 'mid_state' } } },
      mapMemberRow('00000003-0000-4000-8001-000000000000', 'fo1_3', 3),
      parallelMemberRow('00000004-0000-4000-8001-000000000000', 'gold_js_calc', 'fo1_js', 1),
      { id: '00000005-0000-4000-8001-000000000000', message_group_id: '00000076-0000-4000-8001-000000000000', kind: 'tool_call', tool_name: 'gold_js_calc', parent_agent_name: 'gold_js_calc', parent_agent_call_id: 'fo1_js', started_at: AT, finished_at: AT, attrs: { node_type: 'code', language: 'javascript', parent_agent_path: [{ name: 'gold_js_calc', call_id: 'fo1_js', sibling_ordinal: 1 }], code_result_v1: { node_id: 'gold_js_calc', ok: true, result: { grand_total: 99 } } } },
      parallelMemberRow('00000006-0000-4000-8001-000000000000', 'w3a-saved-analyst', 'fo1_an', 2),
    ];

    const grouped = groupTraceStepsByMessageGroup(persistedRows).get('00000076-0000-4000-8001-000000000000')!;
    const actions = buildToolActions(grouped.thinkingSteps, grouped.toolCalls, AT, undefined, undefined);
    expect(actions.filter((a) => a.type === 'map')).toHaveLength(3);
    expect(actions.filter((a) => a.type === 'parallel')).toHaveLength(2);

    const reloadedMsg: ChatMessage = { id: 'm-f5', role: 'assistant', name: 'Medallion', content: 'Ready', createdAt: AT, isPipeline: true, toolActions: actions as unknown as ChatMessage['toolActions'] };
    const runs = buildTranscriptRuns([reloadedMsg], { isPipelineConversation: true, assistantName: 'Medallion' });
    expect(runs).toHaveLength(6);
    expect(runs.find((r) => r.name === 'gold_js_calc')?.stepsCount).toBe(1);

    const ansView = renderWithTheme(<ApplicationAnswerThinking actions={actions as unknown as SubAgentGroupable[]} />);
    await user.click(within(ansView.container).getByRole('button', { name: /Worked for/ }));
    expect(within(ansView.container).getAllByTestId('chat-fanout-map-group')).toHaveLength(1);
    expect(within(ansView.container).getByTestId('chat-fanout-map-bucket-summary-completed')).toHaveTextContent('Completed (3)');
    expect(within(ansView.container).getByTestId('chat-fanout-parallel-group')).toHaveTextContent('Parallel · 2 concurrent runs');
  });
});
