import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import type { EvalRunSummary } from '@/shared/api/generated/model';

import { RUN } from '../__tests__/runAnalyticsFixtures';
import { renderWithEvaluationProviders } from '../__tests__/testUtils';
import { RunVerdict } from './RunVerdict';

function show(summary: Partial<EvalRunSummary>): void {
  renderWithEvaluationProviders(<RunVerdict run={{ ...RUN, summary: { ...RUN.summary, ...summary } as EvalRunSummary }} testId="v" />);
}

describe('RunVerdict', () => {
  it('states the verdict in a word, the reason and the four counts', () => {
    show({});
    expect(screen.getByTestId('v-label')).toHaveTextContent('Warning');
    expect(screen.getByTestId('v-reason')).toHaveTextContent('1 of 1 target(s) missed');
    expect(screen.getByTestId('v')).toHaveTextContent('Cases 3');
    expect(screen.getByTestId('v-met')).toHaveTextContent('Met all targets 0');
    expect(screen.getByTestId('v-missed')).toHaveTextContent('Missed 3');
    expect(screen.getByTestId('v-errors')).toHaveTextContent('Errors 0');
    expect(screen.queryByTestId('v-unscored')).not.toBeInTheDocument();
  });

  it.each([
    ['evaluation.verdict_passed', 'Passed'],
    ['evaluation.verdict_failed', 'Failed'],
    ['evaluation.verdict_none', 'No verdict'],
    // A verdict from a newer server is not a pass.
    ['evaluation.verdict_from_the_future', 'No verdict'],
  ])('reads %s as %s', (verdict, label) => {
    show({ verdict, reasons: [] });
    expect(screen.getByTestId('v-label')).toHaveTextContent(label);
  });

  it('gives every reason, and names the cases without a score', () => {
    show({
      verdict: 'evaluation.verdict_failed',
      reasons: ['evaluation.verdict_reason_score_low', 'evaluation.verdict_reason_limit_reached', 'evaluation.unknown_code'],
      unscored: 2,
    });
    expect(screen.getByTestId('v-reason')).toHaveTextContent(
      /^The score is below 50 · The run reached its limit before every case was scored$/,
    );
    expect(screen.getByTestId('v-unscored')).toHaveTextContent('Not scored 2');
  });

  it('shows nothing when the server sent no summary', () => {
    const { summary: _summary, ...run } = RUN;
    renderWithEvaluationProviders(<RunVerdict run={run} testId="v" />);
    expect(screen.queryByTestId('v')).not.toBeInTheDocument();
  });
});
