/**
 * Heading anchors (issue 3984): the reader scrolls once per page and slug,
 * not again when the same page's text changes (a save, a quick fix). The ids
 * are the renderer's (issue 3986); this page stands in for it.
 */
import { useRef } from 'react';

import { render } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';

import { useHeadingAnchors } from './useHeadingAnchors';

function Page({
  pageKey,
  markdown,
  slug,
}: {
  readonly pageKey: string;
  readonly markdown: string;
  readonly slug: string | null;
}) {
  const ref = useRef<HTMLDivElement>(null);
  useHeadingAnchors(ref, pageKey, markdown, slug);
  const lines = markdown.split('\n').filter((line) => line.startsWith('## '));
  return (
    <div ref={ref}>
      {lines.map((line) => (
        <h2 key={line} id={line.slice(3).toLowerCase()}>
          {line.slice(3)}
        </h2>
      ))}
    </div>
  );
}

const scrolled: Element[] = [];

beforeEach(() => {
  scrolled.length = 0;
  Element.prototype.scrollIntoView = function scrollIntoView(this: Element) {
    scrolled.push(this);
  };
});

describe('useHeadingAnchors', () => {
  it('scrolls to the heading once, and keeps the place when the text changes', () => {
    const view = render(<Page pageKey="a.md" markdown={'## One\n## Two'} slug="two" />);
    expect(scrolled).toHaveLength(1);
    expect(scrolled[0]?.id).toBe('two');

    view.rerender(<Page pageKey="a.md" markdown={'## One\n## Two\n## Three'} slug="two" />);
    expect(scrolled).toHaveLength(1);
    expect(view.container.querySelectorAll('h2')[2]?.id).toBe('three');

    view.rerender(<Page pageKey="b.md" markdown={'## Other'} slug={null} />);
    expect(scrolled).toHaveLength(2);
  });

  it('waits for a linked heading that is not rendered yet', () => {
    const view = render(<Page pageKey="a.md" markdown="" slug="two" />);
    expect(scrolled).toHaveLength(0);
    view.rerender(<Page pageKey="a.md" markdown={'## Two'} slug="two" />);
    expect(scrolled.map((element) => element.id)).toEqual(['two']);
  });
});
