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
});

function Spy({ slugs }: { readonly slugs: readonly string[] }) {
  const ref = useRef<HTMLDivElement>(null);
  const active = useScrollSpy(ref, slugs);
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

  it('has nothing active for a page without sections', () => {
    render(<Spy slugs={[]} />);
    expect(screen.getByTestId('active')).toHaveTextContent('none');
  });
});
