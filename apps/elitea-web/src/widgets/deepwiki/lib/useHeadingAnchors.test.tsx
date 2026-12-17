/**
 * Heading anchors (issue 3984): the reader scrolls once per page and slug,
 * not again when the same page's text changes (a save, a quick fix). The ids
 * are the renderer's (issue 3986); this page stands in for it.
 */
import { useRef } from 'react';

import { render } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { FLASH_ATTRIBUTE, useHeadingAnchors } from './useHeadingAnchors';

function Page({
  pageKey,
  markdown,
  slug,
  jump = null,
}: {
  readonly pageKey: string;
  readonly markdown: string;
  readonly slug: string | null;
  readonly jump?: number | null;
}) {
  const ref = useRef<HTMLDivElement>(null);
  useHeadingAnchors(ref, pageKey, markdown, slug, jump);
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

describe('a jump from the search (issue 3988)', () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  it('flashes the heading for 1.5 s, and scrolls again when the same place is chosen again', () => {
    vi.useFakeTimers();
    const view = render(<Page pageKey="a.md" markdown={'## One\n## Two'} slug="two" jump={1} />);
    const heading = view.container.querySelector('#two');
    expect(scrolled).toHaveLength(1);
    expect(heading).toHaveAttribute(FLASH_ATTRIBUTE, 'true');
    vi.advanceTimersByTime(1500);
    expect(heading).not.toHaveAttribute(FLASH_ATTRIBUTE);

    view.rerender(<Page pageKey="a.md" markdown={'## One\n## Two'} slug="two" jump={2} />);
    expect(scrolled).toHaveLength(2);
    expect(heading).toHaveAttribute(FLASH_ATTRIBUTE, 'true');
  });

  it('does not flash a plain deep link', () => {
    const view = render(<Page pageKey="a.md" markdown={'## One'} slug="one" />);
    expect(view.container.querySelector('#one')).not.toHaveAttribute(FLASH_ATTRIBUTE);
  });
});
