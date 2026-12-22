import { describe, expect, it } from 'vitest';

import { isEmptyNode } from './isEmptyNode';

describe('isEmptyNode', () => {
  it.each([null, undefined, false, ''])('treats %j as empty, as React renders nothing for it', (node) => {
    expect(isEmptyNode(node)).toBe(true);
  });

  it.each([
    { name: 'the number 0', node: 0 },
    { name: 'a space', node: ' ' },
    { name: 'text', node: 'text' },
    { name: 'true', node: true },
    { name: 'an empty array', node: [] },
  ])('treats $name as content', ({ node }) => {
    // 0 renders "0", and a space renders a text node: both take a line. `true` and `[]` render nothing too, but a
    // caller never passes them on purpose; the components keep the set they have always skipped.
    expect(isEmptyNode(node)).toBe(false);
  });
});
