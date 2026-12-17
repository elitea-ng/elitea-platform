/** Scroll-spy (issue 3986): the section the reader is in is the last heading above the line. */
import { useRef } from 'react';

import { act, render, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { activeSlug, useScrollSpy } from './useScrollSpy';

describe('activeSlug', () => {
  it('is the last heading at or above the top band, else the first', () => {
    expect(activeSlug([])).toBeNull();
    expect(
      activeSlug([
        { slug: 'a', top: -300 },
        { slug: 'b', top: 10 },
        { slug: 'c', top: 400 },
      ]),
    ).toBe('b');
    expect(activeSlug([{ slug: 'a', top: 200 }])).toBe('a');
  });

  it('is the last heading at the bottom of the scroll, even below the line', () => {
    const positions = [
      { slug: 'a', top: -300 },
      { slug: 'b', top: 10 },
      { slug: 'c', top: 400 },
    ];
    expect(activeSlug(positions, true)).toBe('c');
    expect(activeSlug([], true)).toBeNull();
  });
});

function Spy({ slugs }: { readonly slugs: readonly string[] }) {
  const ref = useRef<HTMLDivElement>(null);
  const [active] = useScrollSpy(ref, slugs);
  return (
    <div style={{ overflowY: 'auto' }} data-testid="scroller">
      <div ref={ref}>
        {slugs.map((slug) => (
          <h2 key={slug} id={slug}>
            {slug}
          </h2>
        ))}
        <output data-testid="active">{active ?? 'none'}</output>
      </div>
    </div>
  );
}

const SLUGS = ['one', 'two', 'three'];

describe('useScrollSpy', () => {
  it('follows the scroll of the nearest scrolling ancestor', () => {
    const tops: Record<string, number> = { one: 0, two: 300, three: 600 };
    const spy = vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(function rect(this: HTMLElement) {
      return { top: tops[this.id] ?? 0 } as DOMRect;
    });
    try {
      render(<Spy slugs={SLUGS} />);
      expect(screen.getByTestId('active')).toHaveTextContent('one');
      tops.one = -400;
      tops.two = -100;
      tops.three = 200;
      act(() => {
        screen.getByTestId('scroller').dispatchEvent(new Event('scroll'));
      });
      expect(screen.getByTestId('active')).toHaveTextContent('two');
    } finally {
      spy.mockRestore();
    }
  });

  it('ignores an element elsewhere in the app that carries the same id', () => {
    const outside = document.createElement('h2');
    outside.id = 'two';
    document.body.prepend(outside);
    const tops: Record<string, number> = { one: -400, two: -100, three: 200 };
    const spy = vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(function rect(this: HTMLElement) {
      // The stray element would read as "passed"; the article's own heading is below the line.
      if (this === outside) return { top: -50 } as DOMRect;
      return { top: this.id === 'two' ? 300 : (tops[this.id] ?? 0) } as DOMRect;
    });
    try {
      render(<Spy slugs={SLUGS} />);
      expect(screen.getByTestId('active')).toHaveTextContent('one');
    } finally {
      spy.mockRestore();
      outside.remove();
    }
  });

  it('has nothing active for a page without sections', () => {
    render(<Spy slugs={[]} />);
    expect(screen.getByTestId('active')).toHaveTextContent('none');
  });
});
