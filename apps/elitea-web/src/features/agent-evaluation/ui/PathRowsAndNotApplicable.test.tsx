/**
 * Review of issue 4135: a path group the case has no rule for reads "Not
 * applicable" (not "Not scored (skipped)"), and the run form says that the
 * combined Expected path row and its three groups are one or the other.
 */
import { screen } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import type { EvalRun, EvalRunResult } from '@/shared/api/generated/model';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';

import { renderWithEvaluationProviders } from '../__tests__/testUtils';
import type { EvalDimension } from '../model/types';
import { RunStartForm } from './RunStartForm';
import { ScorecardResultRow } from './ScorecardResultRow';

beforeEach(() => configureGeneratedClient({ baseUrl: '/api/v2' }));
afterEach(() => resetGeneratedClient());

function result(status: EvalRunResult['status']): EvalRunResult {
  return {
    id: '00000001-0000-4000-8001-000000000000', run_id: '00000009-0000-4000-8001-000000000000',
    dataset_case_id: '00000011-0000-4000-8001-000000000000', dimension_id: '00000007-0000-4000-8001-000000000000',
    status, native_score: null, normalized_score: null, target_met: null,
    verdict: { reason: 'Not applicable: this case has no forbidden tools', not_applicable: true },
  };
}

describe('a result that is not applicable', () => {
  it('reads Not applicable, never Not scored', () => {
    renderWithEvaluationProviders(
      <ScorecardResultRow projectId={undefined} run={{ id: '9' } as unknown as EvalRun} result={result('not_applicable')} dimensionNames={new Map()} />,
    );
    const row = screen.getByTestId('scorecard-result-00000001-0000-4000-8001-000000000000');
    expect(row).toHaveTextContent('Not applicable');
    expect(row).not.toHaveTextContent('Not scored');
  });

  it('still reads a skipped result as not scored', () => {
    renderWithEvaluationProviders(
      <ScorecardResultRow projectId={undefined} run={{ id: '9' } as unknown as EvalRun} result={result('skipped')} dimensionNames={new Map()} />,
    );
    expect(screen.getByTestId('scorecard-result-00000001-0000-4000-8001-000000000000')).toHaveTextContent('Not scored (skipped)');
  });
});

function dimension(id: string, name: string, engine: 'path' | 'ai'): EvalDimension {
  return {
    id, name, description: '', tier: 'platform', application_id: null, allowed_engines: [engine], scale_type: 'binary', scale_min: 0, scale_max: 1,
    polarity: 'higher_better', default_weight: 1, default_target: null, default_target_operator: '', code: '', return_contract: '',
  };
}

describe('the run form and the path rows', () => {
  const props = {
    projectId: undefined, runs: undefined, datasets: [], suites: [], applicationId: undefined, applicationVersionId: undefined,
    isStarting: false, error: null, onStart: vi.fn(),
  };

  it('says the combined row and the groups are one or the other when a path row is offered', () => {
    renderWithEvaluationProviders(
      <RunStartForm {...props} dimensions={[dimension('1', 'Expected path', 'path'), dimension('2', 'Tone', 'ai')]} />,
    );
    expect(screen.getByTestId('run-path-rows-hint')).toHaveTextContent('Select either Expected path or the groups, not both');
  });

  it('says nothing about path rows when none is offered', () => {
    renderWithEvaluationProviders(<RunStartForm {...props} dimensions={[dimension('2', 'Tone', 'ai')]} />);
    expect(screen.queryByTestId('run-path-rows-hint')).toBeNull();
  });
});
