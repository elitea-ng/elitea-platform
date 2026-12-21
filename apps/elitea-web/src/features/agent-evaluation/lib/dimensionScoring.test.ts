import { describe, expect, it } from 'vitest';

import type { EvalDimension } from '../model/types';
import { codeOnlyReason, isScorableByThisRelease } from './dimensionScoring';

function dimension(engines: EvalDimension['allowed_engines']): EvalDimension {
  return { allowed_engines: engines } as EvalDimension;
}

describe('which dimensions this release can score', () => {
  it('scores a dimension that allows the AI judge or a human', () => {
    expect(isScorableByThisRelease(dimension(['ai']))).toBe(true);
    expect(isScorableByThisRelease(dimension(['code', 'human']))).toBe(true);
    expect(isScorableByThisRelease(dimension(['code', 'ai']))).toBe(true);
  });

  it('does not score a dimension that allows only the Code engine, and says why', () => {
    expect(isScorableByThisRelease(dimension(['code']))).toBe(false);
    expect(codeOnlyReason()).toContain('Code engine');
  });
});
