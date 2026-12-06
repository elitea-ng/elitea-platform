import { fireEvent, screen, within } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import type { SubAgentGroupable } from '../../lib/subAgentGrouping';
import { ApplicationAnswerThinking } from './ApplicationAnswerThinking';

const at = '2026-10-16T10:00:00Z';
const coord = (id: string, name: string) => ({ id, type: 'llm', name, status: 'complete', content: name, created_at: at, timestamp: at });
// The delegation wrapper the parent's ToolNode emits, then the child's inner chip.
const wrapper = (id: string, name: string, ordinal: number, status = 'complete') => ({
  id, type: 'tool', name, original_name: name, parent_agent_call_id: id, sibling_ordinal: ordinal, status,
  toolMeta: { toolkit_type: 'application' }, created_at: at, timestamp: at,
});
const inner = (id: string, owner: { name: string; call_id: string; sibling_ordinal?: number }[], status = 'complete') => ({
  id, type: 'tool', name: 'search', status, parent_agent_name: owner.at(-1)?.name, parent_agent_call_id: owner.at(-1)?.call_id,
  parent_agent_path: owner, created_at: at, timestamp: at, toolOutputs: 'ok',
});

const actions = (list: object[]) => list as unknown as SubAgentGroupable[];
const summaries = () => screen.queryAllByTestId(/chat-answer-nested-agent-accordion-summary-/).map((node) => node.textContent);

describe('ApplicationAnswerThinking', () => {
  it('gives two parallel calls of one sub-agent their own ordinal labels and never merges them', () => {
    renderWithTheme(
      <ApplicationAnswerThinking
        isStreaming
        actions={actions([
          coord('c1', 'Plan'),
          wrapper('call-a', 'Sub', 1, 'processing'),
          wrapper('call-b', 'Sub', 2, 'processing'),
          inner('i1', [{ name: 'Sub', call_id: 'call-a', sibling_ordinal: 1 }]),
          inner('i2', [{ name: 'Sub', call_id: 'call-b', sibling_ordinal: 2 }]),
        ])}
      />,
    );
    expect(summaries()).toEqual(['Sub (1)', 'Sub (2)']);
  });

  it('labels a nested instance with its full breadcrumb', () => {
    renderWithTheme(
      <ApplicationAnswerThinking
        isStreaming
        actions={actions([inner('i1', [{ name: 'Pipeline', call_id: 'p1' }, { name: 'Agent', call_id: 'a1' }])])}
      />,
    );
    expect(summaries()).toEqual(['Pipeline ▸ Agent']);
  });

  it('interleaves coordinator runs and sub-agents in timeline order', () => {
    renderWithTheme(
      <ApplicationAnswerThinking
        isStreaming
        actions={actions([coord('c1', 'Plan'), wrapper('call-a', 'Sub', 1), coord('c2', 'Summarise')])}
      />,
    );
    const details = screen.getByTestId('chat-answer-thought-accordion');
    const order = within(details)
      .getAllByText(/Plan|Summarise|^Sub$/)
      .map((node) => node.textContent);
    expect(order[0]).toBe('Plan');
    expect(order.at(-1)).toBe('Summarise');
  });

  it('stays folded while streaming and after, until the reader opens it', () => {
    const list = actions([coord('c1', 'Plan')]);
    const { rerender } = renderWithTheme(<ApplicationAnswerThinking isStreaming actions={list} />);
    const button = () => screen.getByRole('button', { name: /Worked for/ });
    expect(button().getAttribute('aria-expanded')).toBe('false');
    fireEvent.click(button());
    expect(button().getAttribute('aria-expanded')).toBe('true');
    rerender(<ApplicationAnswerThinking isStreaming={false} actions={list} />);
    expect(button().getAttribute('aria-expanded')).toBe('true');
    fireEvent.click(button());
    expect(button().getAttribute('aria-expanded')).toBe('false');
  });

  it('stops the shimmer of an instance that owns a pending card', () => {
    const key = JSON.stringify([['Sub', 'call-a']]);
    renderWithTheme(
      <ApplicationAnswerThinking
        isStreaming
        pendingInstanceKeys={new Set([key])}
        actions={actions([inner('i1', [{ name: 'Sub', call_id: 'call-a' }], 'processing')])}
      />,
    );
    const summary = screen.getByTestId('chat-answer-nested-agent-accordion-summary-Sub');
    expect(summary.querySelector('.MuiCircularProgress-root')).toBeNull();
  });

  it('memoizes completed action rows so appending a streaming action does not re-stringify prior rows', () => {
    const completedSerialize = vi.fn(() => ({ ok: true }));
    const firstCompleted = {
      id: 'c1',
      type: 'tool',
      name: 'lookup',
      status: 'complete',
      created_at: at,
      timestamp: at,
      toolOutputs: { toJSON: completedSerialize },
    };
    const secondAction = {
      id: 'c2',
      type: 'tool',
      name: 'search',
      status: 'processing',
      created_at: at,
      timestamp: at,
      toolOutputs: 'partial',
    };

    const { rerender } = renderWithTheme(
      <ApplicationAnswerThinking isStreaming actions={actions([firstCompleted])} />,
    );
    expect(completedSerialize).toHaveBeenCalledTimes(1);

    rerender(
      <ApplicationAnswerThinking
        isStreaming
        actions={actions([firstCompleted, secondAction])}
      />,
    );
    expect(completedSerialize).toHaveBeenCalledTimes(1);
  });

  it('renders each tool step as a calm quiet row without complete pill or raw JSON dump', () => {
    renderWithTheme(
      <ApplicationAnswerThinking
        actions={actions([
          { id: 'c1', type: 'tool', name: 'lookup', status: 'complete', created_at: at, timestamp: at, toolOutputs: 'found' },
          { id: 'c2', type: 'tool', name: 'spawn_agent', status: 'complete', created_at: at, timestamp: at, toolOutputs: 'spawned' },
          { id: 'c3', type: 'tool', name: 'search_capabilities', status: 'complete', created_at: at, timestamp: at, toolOutputs: 'caps' },
        ])}
      />,
    );
    fireEvent.click(screen.getByRole('button', { name: /Worked for/ }));
    const row = screen.getByTestId('chat-tool-action');
    expect(row.getAttribute('data-tool-action-name')).toBe('lookup');
    expect(within(row).getByText('Toolkit call:')).toBeVisible();
    expect(within(row).getByText('lookup')).toBeVisible();
    expect(within(row).queryByText('complete')).toBeNull();
    expect(within(row).queryByText('found')).toBeNull();
    expect(screen.queryByText('spawn_agent')).toBeNull();
    expect(screen.queryByText('search_capabilities')).toBeNull();
  });

  it('keeps failed and HITL-paused orchestrator plumbing actions visible for operator diagnosis', () => {
    renderWithTheme(
      <ApplicationAnswerThinking
        actions={actions([
          { id: 'c1', type: 'tool', name: 'spawn_agent', status: 'error', isError: true, created_at: at, timestamp: at, content: 'Quota exceeded' },
          { id: 'c2', type: 'tool', name: 'search_capabilities', status: 'action_required', created_at: at, timestamp: at, content: 'Needs confirmation' },
        ])}
      />,
    );
    fireEvent.click(screen.getByRole('button', { name: /Worked for/ }));
    const rows = screen.getAllByTestId('chat-tool-action');
    expect(rows.map((r) => r.getAttribute('data-tool-action-name'))).toEqual([
      'spawn_agent',
      'search_capabilities',
    ]);
    expect(within(rows[0]!).getByText('Quota exceeded')).toBeVisible();
  });
});
