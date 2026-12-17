import { describe, expect, it } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import type { ContextBudgetStats } from '../lib/contextStatus';
import { toContextBudgetStats } from '../lib/contextStatus';
import { ContextBudgetCollapsed, ContextBudgetPanel } from './ContextBudgetPanel';

const NBSP = '\u00a0';

function statsFrom(overrides: Readonly<Record<string, unknown>> = {}): ContextBudgetStats {
  const stats = toContextBudgetStats({
    current_tokens: 12000,
    max_tokens: 128000,
    message_groups_in_context: 9,
    strategy_name: 'sliding_window_with_summary',
    context_analytics: { summaries_generated: 3 },
    ...overrides,
  });
  if (!stats) throw new Error('fixture did not narrow');
  return stats;
}

describe('ContextBudgetPanel', () => {
  it('labels provider counts separately and preserves the combined-window denominator', () => {
    const stats = statsFrom({ current_tokens: 120000, max_tokens: 269280, runtime_context: { active: false, measurement: {
      version: 1, phase: 'measured', budget_mode: 'balanced', total_tokens: 272000,
      reserved_output_tokens: 64000, safety_margin_tokens: 2720,
      provider_usage: { input_tokens: 100000, output_tokens: 20000 },
    } } });
    const { getByTestId, getByText, queryByText } = renderWithTheme(<ContextBudgetPanel stats={stats} />);
    expect(getByTestId('context-budget-tokens').textContent).toBe(`120${NBSP}000 / 269${NBSP}280 tokens`);
    expect(getByTestId('context-budget-stat-provider-input').textContent).toBe(`Input used:100${NBSP}000`);
    expect(getByTestId('context-budget-stat-provider-output').textContent).toBe(`Output used:20${NBSP}000`);
    expect(getByText(/Provider-reported input and output/)).toBeTruthy();
    expect(queryByText(/Estimated input for the latest model call/)).toBeNull();
  });
  it('distinguishes Auto minimum allowance from a fixed output reservation', () => {
    const stats = statsFrom({ runtime_context: { active: false, measurement: {
      version: 1, phase: 'measured', budget_mode: 'balanced', total_tokens: 272000,
      reserved_output_tokens: 1024, safety_margin_tokens: 2720, auto_output: true,
    } } });
    const { getByTestId, getByText, rerender } = renderWithTheme(<ContextBudgetPanel stats={stats} />);
    expect(getByTestId('context-budget-stat-output').textContent).toBe(`Minimum output allowance (Auto):1${NBSP}024`);
    expect(getByText(/Auto lets output use remaining window space/)).toBeTruthy();
    if (!stats.runtime) throw new Error('missing runtime fixture');
    rerender(<ContextBudgetPanel stats={{ ...stats, runtime: { ...stats.runtime, autoOutput: false } }} />);
    expect(getByTestId('context-budget-stat-output').textContent).toBe(`Reserved for output:1${NBSP}024`);
  });

  it('explains a provider input ceiling below the combined window allocation', () => {
    const stats: ContextBudgetStats = {
      ...statsFrom({ max_tokens: 272000 }),
      runtime: { autoOutput: false, phase: 'measured', active: false, legacy: false, totalTokens: 400000, reservedOutputTokens: 8192, safetyMarginTokens: 4000 },
    };
    const { getByTestId, rerender, queryByTestId } = renderWithTheme(<ContextBudgetPanel stats={stats} />);
    expect(getByTestId('context-budget-stat-input-limit').textContent).toBe(`Provider input limit:272${NBSP}000`);
    rerender(<ContextBudgetPanel stats={{ ...stats, maxTokens: 387808 }} />);
    expect(queryByTestId('context-budget-stat-input-limit')).toBeNull();
  });

  it('renders the grouped token counts, the percentage and the three stat rows', () => {
    const { getByTestId } = renderWithTheme(<ContextBudgetPanel stats={statsFrom()} />);

    expect(getByTestId('context-budget-tokens').textContent).toBe(`12${NBSP}000 / 128${NBSP}000 tokens`);
    expect(getByTestId('context-budget-utilization').textContent).toBe('9%');
    expect(getByTestId('context-budget-stat-messages').textContent).toBe('Messages:9');
    expect(getByTestId('context-budget-stat-summaries').textContent).toBe('Summaries:3');
    expect(getByTestId('context-budget-stat-strategy').textContent).toBe('Strategy:sliding window with summary');
  });

  // #3939: the compact card keeps the reading and folds the breakdown away.
  it('keeps the token line and the bar but hides the breakdown while folded', () => {
    const { getByTestId, queryByTestId } = renderWithTheme(
      <ContextBudgetPanel stats={statsFrom()} expanded={false} onToggleExpanded={() => {}} />,
    );

    expect(getByTestId('context-budget-utilization').textContent).toBe('9%');
    expect(getByTestId('context-budget-progress')).toBeInTheDocument();
    expect(queryByTestId('context-budget-details')).toBeNull();
    expect(queryByTestId('context-budget-stat-messages')).toBeNull();
  });

  it('keeps a compaction notice visible while folded', () => {
    const compacting = statsFrom({ runtime_context: { active: true, measurement: {
      version: 1, phase: 'compacting', budget_mode: 'balanced', total_tokens: 128000, reserved_output_tokens: 4096, safety_margin_tokens: 1024,
    } } });
    const { getByText, queryByTestId } = renderWithTheme(
      <ContextBudgetPanel stats={compacting} expanded={false} onToggleExpanded={() => {}} />,
    );

    expect(getByText('Compacting context…')).toBeInTheDocument();
    expect(queryByTestId('context-budget-details')).toBeNull();
  });

  it('offers no fold control where the card cannot be folded', () => {
    const { queryByTestId } = renderWithTheme(<ContextBudgetPanel stats={statsFrom()} />);

    expect(queryByTestId('context-budget-toggle')).toBeNull();
    expect(queryByTestId('context-budget-details')).not.toBeNull();
  });

  it('shows unknown usage without a percentage or progress bar when capacity is unavailable', () => {
    const { getByTestId, queryByTestId } = renderWithTheme(
      <ContextBudgetPanel stats={statsFrom({ max_tokens: 0 })} />,
    );

    expect(getByTestId('context-budget-tokens').textContent).toBe('Usage not yet measured');
    expect(getByTestId('context-budget-utilization').textContent).toBe('—');
    expect(getByTestId('context-budget-stat-mode').textContent).toBe('Window:Balanced');
    expect(queryByTestId('context-budget-progress')).toBeNull();
    expect(queryByTestId('context-budget-stat-summaries')).toBeNull();
    expect(queryByTestId('context-budget-stat-strategy')).toBeNull();
  });

  it('shows the warning icon and caps the bar once the budget is exceeded', () => {
    const { getByTestId } = renderWithTheme(
      <ContextBudgetPanel stats={statsFrom({ current_tokens: 200000 })} />,
    );

    expect(getByTestId('context-budget-utilization').textContent).toBe('156%');
    expect(getByTestId('context-budget-attention-icon')).toBeTruthy();
    // The bar caps at 100 even though the label above it says 156% — the
    // width comes from the same capped number.
    expect(getByTestId('context-budget-progress').getAttribute('data-percentage')).toBe('100');
  });

  it('omits the warning icon below the budget and sizes the bar to the real percentage', () => {
    const { getByTestId, queryByTestId } = renderWithTheme(<ContextBudgetPanel stats={statsFrom()} />);

    expect(queryByTestId('context-budget-attention-icon')).toBeNull();
    expect(getByTestId('context-budget-progress').getAttribute('data-percentage')).toBe('9');
  });
});

/**
 * The collapsed rail's own form, which did not exist.
 *
 * `ContextBudget` rendered the full card whatever the rail's width, so in the
 * 3.25rem collapsed rail every line of it wrapped to one word and the card
 * overflowed past the right edge of the viewport (measured: its children sat
 * at x=2002 in a 2000px viewport). The production rail shows the percentage
 * and a short status line there, and nothing else — `ContextBudgetInfo.jsx`'s
 * `if (collapsed) return <ContextBudgetCollapsed/>` branch.
 */
// Issue 2123 (owner decision): the default applies to new conversations only, so the panel reports THIS
// conversation's window: the one its latest reply ran with, not the strategy resolved from the reader's default.
describe('the Window the panel reports (issue 2123)', () => {
  it('is the window the latest reply of the conversation ran with, over the resolved strategy', () => {
    const stats = statsFrom({ budget_mode: 'balanced', current_tokens: 4000, max_tokens: 387808, runtime_context: { active: false, measurement: {
      version: 1, phase: 'measured', budget_mode: 'full', total_tokens: 400000,
      reserved_output_tokens: 8192, safety_margin_tokens: 4000,
    } } });
    const { getByTestId } = renderWithTheme(<ContextBudgetPanel stats={stats} />);
    expect(getByTestId('context-budget-stat-mode').textContent).toBe('Window:Full');
    expect(getByTestId('context-budget-stat-window').textContent).toBe(`Total window:400${NBSP}000`);
    expect(getByTestId('context-budget-utilization').textContent).toBe('1%');
  });

  it('falls back to the conversation strategy before any reply is measured', () => {
    const stats = statsFrom({ budget_mode: 'full', max_tokens: 0 });
    const { getByTestId } = renderWithTheme(<ContextBudgetPanel stats={stats} />);
    expect(getByTestId('context-budget-stat-mode').textContent).toBe('Window:Full');
  });

  it('labels the edit control as the default for new conversations', () => {
    const { getByTestId } = renderWithTheme(<ContextBudgetPanel stats={statsFrom()} onEdit={() => undefined} />);
    expect(getByTestId('context-budget-edit-button').getAttribute('aria-label')).toBe('Edit the default for new conversations');
  });
});

describe('ContextBudgetCollapsed', () => {
  it('shows only the percentage and the status line', () => {
    const { getByTestId, queryByTestId } = renderWithTheme(
      <ContextBudgetCollapsed stats={statsFrom()} />,
    );

    expect(getByTestId('context-budget-collapsed')).toBeTruthy();
    expect(getByTestId('context-budget-utilization').textContent).toBe('9%');
    expect(getByTestId('context-budget-progress').getAttribute('data-percentage')).toBe('9');
    // None of the card's own rows: no title, no token line, no stat rows.
    expect(queryByTestId('context-budget-tokens')).toBeNull();
    expect(queryByTestId('context-budget-stat-messages')).toBeNull();
    expect(queryByTestId('context-budget-stat-summaries')).toBeNull();
    expect(queryByTestId('context-budget-stat-strategy')).toBeNull();
  });

  it('caps the status line at 100% while the label keeps the true figure', () => {
    const { getByTestId } = renderWithTheme(
      <ContextBudgetCollapsed stats={statsFrom({ current_tokens: 200000 })} />,
    );

    expect(getByTestId('context-budget-utilization').textContent).toBe('156%');
    expect(getByTestId('context-budget-progress').getAttribute('data-percentage')).toBe('100');
  });
});
