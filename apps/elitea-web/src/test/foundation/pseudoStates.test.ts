import { describe, expect, it } from 'vitest';

import { drawnSelector, splitSelectors } from './pseudoStates';

const hover = () => 'data-drawn-hover';

describe('drawn states', () => {
  it('splits a selector list only at its top-level commas', () => {
    expect(splitSelectors('.a:hover:not(.b, .c), .d[title="x,y"], .e')).toEqual([
      '.a:hover:not(.b, .c)',
      '.d[title="x,y"]',
      '.e',
    ]);
  });

  it('copies only the selectors with the state, the state turned into its attribute', () => {
    expect(drawnSelector('.a:hover, .b, .c:hover .d', /:hover/g, hover)).toBe(
      '.a[data-drawn-hover], .c[data-drawn-hover] .d',
    );
    expect(drawnSelector('.a, .b', /:hover/g, hover)).toBe('');
  });

  it('turns each kind of focus into its own attribute', () => {
    const focus = /:focus-visible|\.Mui-focusVisible|:focus-within|:focus(?![-\w])/g;
    const attribute: Record<string, string> = {
      ':focus-visible': 'data-drawn-focus',
      ':focus': 'data-drawn-focus',
      ':focus-within': 'data-drawn-focus-within',
      '.Mui-focusVisible': 'data-drawn-focus-visible',
    };
    expect(
      drawnSelector(
        '.a:focus-visible, .b.Mui-focusVisible, .c:focus-within, .d:focus',
        focus,
        (m) => attribute[m] ?? '',
      ),
    ).toBe('.a[data-drawn-focus], .b[data-drawn-focus-visible], .c[data-drawn-focus-within], .d[data-drawn-focus]');
  });
});
