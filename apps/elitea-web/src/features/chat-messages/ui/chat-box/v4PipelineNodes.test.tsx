import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import type { ToolActionDraft } from '@/entities/message/lib/toolActions';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { groupCodeNodeActions } from '../../lib/codeNodeGrouping';
import { buildPipelineTimelineItems } from '../../lib/pipelineTimelineItems';
import type { SubAgentGroupable } from '../../lib/subAgentGrouping';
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
});
