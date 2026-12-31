import { describe, expect, it } from 'vitest';

import { BORDER_WIDTH, SIZE_STEPS, sizeRem } from '../sizes';

/** The steps of R-T19 in rem, written out: a changed step is a visible change on every screen that takes it. */
const REM: Record<(typeof SIZE_STEPS)[number], string> = {
  8: '0.5rem',
  12: '0.75rem',
  14: '0.875rem',
  16: '1rem',
  20: '1.25rem',
  24: '1.5rem',
  28: '1.75rem',
  32: '2rem',
  36: '2.25rem',
  40: '2.5rem',
  48: '3rem',
  60: '3.75rem',
  160: '10rem',
  192: '12rem',
  256: '16rem',
  320: '20rem',
  400: '25rem',
  500: '31.25rem',
};

describe('the set of sizes (R-T19)', () => {
  it('has these steps and no others, each in rem', () => {
    expect(Object.fromEntries(SIZE_STEPS.map((step) => [step, sizeRem(step)]))).toEqual(REM);
  });

  it('takes only a step by its type', () => {
    // @ts-expect-error 56 is not a step: a size outside the set is a type error.
    expect(sizeRem(56)).toBe('3.5rem');
  });

  it('has two border widths, 1px and 2px at the 16px browser default', () => {
    expect(BORDER_WIDTH).toEqual({ thin: '0.0625rem', thick: '0.125rem' });
  });
});
