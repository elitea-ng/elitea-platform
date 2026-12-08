import { useEffect } from 'react';
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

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
        projectId="7"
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
});
