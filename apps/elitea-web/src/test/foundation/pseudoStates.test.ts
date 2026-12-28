import { describe, expect, it } from 'vitest';

import { drawnSelector, splitSelectors, STATES } from './pseudoStates';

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

  it('turns each kind of focus, hover and press into its own attribute', () => {
    const drawn = (selector: string) =>
      STATES.map(([state, attributeOf]) => drawnSelector(selector, state, attributeOf));
    expect(drawn('.a:focus-visible, .b.Mui-focusVisible, .c:focus-within, .d:focus')).toEqual([
      '.a[data-drawn-focus], .b[data-drawn-focus-visible], .c[data-drawn-focus-within], .d[data-drawn-focus]',
      '',
      '',
    ]);
    expect(drawn('.a:hover, .b:active')).toEqual(['', '.a[data-drawn-hover]', '.b[data-drawn-active]']);
  });
});
