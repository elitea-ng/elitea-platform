/**
 * The progress card (issue 3989) with and without the engine's page counts
 * (E1, issue 3985): "x of y pages" and the pages written so far appear only
 * when the run reports them.
 */
import { ThemeProvider } from '@mui/material/styles';
import { render, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';

import type { GenerationRun } from '../model/useGenerationRun';
import { elapsedLabel, WikiGenerationCard } from './WikiGenerationCard';

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

function run(over: Partial<GenerationRun>): GenerationRun {
  return {
    available: true,
    kind: 'wiki',
    regeneratePage: vi.fn(),
    slots: { free: 2, total: 5, canStart: true },
    canStart: true,
    hasWiki: true,
    running: true,
    shown: true,
    status: 'running',
    message: 'Writing pages',
    steps: [],
    startedAt: Date.now() - 61_000,
    counts: null,
    written: [],
    planner: 'cluster',
    setPlanner: vi.fn(),
    excludeTests: true,
    setExcludeTests: vi.fn(),
    startError: null,
    setStartError: vi.fn(),
    stopping: false,
    start: vi.fn(),
    stop: vi.fn(),
    confirmOpen: false,
    request: vi.fn(),
    confirm: vi.fn(),
    cancelConfirm: vi.fn(),
    dismiss: vi.fn(),
    ...over,
  };
}

function show(value: GenerationRun) {
  return render(
    <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
      <WikiGenerationCard run={value} />
    </ThemeProvider>,
  );
}

describe('WikiGenerationCard', () => {
  it('shows the step and the elapsed time, and no count, without page counts', () => {
    show(run({}));
    expect(screen.getByTestId('wiki-generation-headline')).toHaveTextContent('Generating · Writing pages · 1:01');
    expect(screen.queryByTestId('wiki-generation-counts')).toBeNull();
    expect(screen.queryByTestId('wiki-generation-written')).toBeNull();
  });

  it('shows "x of y pages" and the written pages with ⟳ when counts arrive, and keeps the count out of the headline', () => {
    show(run({ message: '12 of 24 pages: Storage', counts: { done: 12, total: 24, failed: 0 }, written: ['Router', 'Storage'] }));
    expect(screen.getByTestId('wiki-generation-headline')).toHaveTextContent('Generating · 1:01');
    expect(screen.getByTestId('wiki-generation-counts')).toHaveTextContent('12 of 24 pages');
    expect(screen.getByTestId('wiki-generation-written')).toHaveTextContent('RouterStorage');
  });

  it('counts failed pages', () => {
    show(run({ counts: { done: 10, total: 24, failed: 2 } }));
    expect(screen.getByTestId('wiki-generation-counts')).toHaveTextContent('10 of 24 pages (2 failed)');
  });

  it('names a page regeneration (issue 3994 L7) and offers no whole-wiki Retry when it fails', () => {
    show(run({ kind: 'page', counts: { done: 0, total: 1, failed: 0 } }));
    expect(screen.getByTestId('wiki-generation-headline')).toHaveTextContent('Regenerating page · 1:01');
    show(run({ kind: 'page', running: false, status: 'error', message: 'the model timed out' }));
    expect(screen.getByText('Page regeneration failed')).toBeInTheDocument();
    expect(screen.queryByTestId('wiki-generation-retry')).toBeNull();
    show(run({ kind: 'page', running: false, status: 'completed' }));
    expect(screen.getByText('Page regenerated')).toBeInTheDocument();
  });

  it('renders nothing when no run is shown', () => {
    const { container } = show(run({ shown: false, running: false, status: 'idle' }));
    expect(container).toBeEmptyDOMElement();
  });
});

describe('elapsedLabel', () => {
  it('counts minutes and seconds, and hours when there are some', () => {
    expect(elapsedLabel(0)).toBe('0:00');
    expect(elapsedLabel(161_000)).toBe('2:41');
    expect(elapsedLabel(3_723_000)).toBe('1:02:03');
    expect(elapsedLabel(-5)).toBe('0:00');
  });
});
