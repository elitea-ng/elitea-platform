import { describe, expect, it } from 'vitest';

import type { EvalDimension } from '../model/types';
import { codeOnlyReason, isScorable, splitByScorability } from './dimensionScoring';

function dimension(engines: EvalDimension['allowed_engines']): EvalDimension {
  return { allowed_engines: engines } as EvalDimension;
}

describe('which dimensions a run can score on this deployment', () => {
  it('scores a dimension that allows the AI judge or a human, with or without a code sandbox', () => {
    for (const codeAvailable of [true, false]) {
      expect(isScorable(dimension(['ai']), codeAvailable)).toBe(true);
      expect(isScorable(dimension(['human']), codeAvailable)).toBe(true);
    }
  });

  it('scores a dimension that allows the tool path check, with or without a code sandbox', () => {
    for (const codeAvailable of [true, false]) {
      expect(isScorable(dimension(['path']), codeAvailable)).toBe(true);
    }
  });

  it('scores a Code-only dimension only where the deployment has a code sandbox', () => {
    expect(isScorable(dimension(['code']), true)).toBe(true);
    expect(isScorable(dimension(['code']), false)).toBe(false);
  });

  it('says why a Code-only dimension is not scored, and what to do', () => {
    expect(codeOnlyReason()).toContain('no code sandbox');
    expect(codeOnlyReason()).toContain('administrator');
  });

  it('splits a library into what a run offers and what it names with the reason', () => {
    const library = [dimension(['ai']), dimension(['code'])];
    expect(splitByScorability(library, true).unscored).toHaveLength(0);
    expect(splitByScorability(library, false).runnable).toHaveLength(1);
    expect(splitByScorability(library, false).unscored).toHaveLength(1);
  });
});
