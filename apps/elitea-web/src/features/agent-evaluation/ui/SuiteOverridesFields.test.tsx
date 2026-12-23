/**
 * Issues 4140 and 4148 with the Code engine (issue 4128): a suite can re-weight
 * and retarget a Code dimension like any other, and only the built-in
 * expected-path dimension keeps its fixed target.
 */
import { screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { renderWithEvaluationProviders } from '../__tests__/testUtils';
import { EVAL_ENGINE, EVAL_POLARITY, EVAL_SCALE_TYPE, EVAL_TIER, type EvalDimension } from '../model/types';
import { SuiteOverridesFields } from './SuiteOverridesFields';

function dimension(id: string, name: string, engines: EvalDimension['allowed_engines']): EvalDimension {
  return {
    id,
    uuid: `u${id}`,
    name,
    description: '',
    tier: EVAL_TIER.project,
    application_id: null,
    allowed_engines: engines,
    scale_type: EVAL_SCALE_TYPE.continuous,
    scale_min: 0,
    scale_max: 100,
    polarity: EVAL_POLARITY.higherBetter,
    default_weight: 1,
    default_target: null,
    default_target_operator: '',
    code: '',
    return_contract: '',
  };
}

describe('suite overrides by engine', () => {
  it('offers a weight and a target for a Code dimension, and none for the expected-path dimension', () => {
    renderWithEvaluationProviders(
      <SuiteOverridesFields
        dimensions={[
          dimension('1', 'Marker', [EVAL_ENGINE.code]),
          dimension('2', 'Helpful', [EVAL_ENGINE.ai]),
          dimension('3', 'Expected path', [EVAL_ENGINE.path]),
        ]}
        overrides={{}}
        excludedCases=""
        disabled={false}
        onOverrides={vi.fn()}
        onExcluded={vi.fn()}
      />,
    );
    expect(screen.getByTestId('suite-override-1')).toBeInTheDocument();
    expect(screen.getByTestId('suite-override-weight-1')).toBeInTheDocument();
    expect(screen.getByTestId('suite-override-2')).toBeInTheDocument();
    expect(screen.queryByTestId('suite-override-3')).not.toBeInTheDocument();
  });
});
