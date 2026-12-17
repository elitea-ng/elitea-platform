/**
 * The searched words, highlighted in the opened page (issue 3988) through the
 * CSS Highlight API — ranges over the text, never a rewritten DOM.
 */
import { useRef } from 'react';

import { render } from '@testing-library/react';
import { afterEach, describe, expect, it } from 'vitest';

import { TERM_HIGHLIGHT, termOffsets, useTermHighlight } from './useTermHighlight';

describe('termOffsets', () => {
  it('finds words at word starts, as prefixes, through case and accents', () => {
    expect(termOffsets('The Router reroutes', ['rout'])).toEqual([[4, 8]]);
    expect(termOffsets('Un résumé', ['resume'])).toEqual([[3, 9]]);
    expect(termOffsets('nothing here', ['absent'])).toEqual([]);
  });

  it('maps a ligature and a decomposed accent back onto exactly their own text', () => {
    expect(termOffsets('the ﬁle list', ['file'])).toEqual([[4, 7]]);
    expect(termOffsets('a re\u0301sume\u0301 here', ['resume'])).toEqual([[2, 10]]);
  });

  it('counts offsets in UTF-16, as a Range does', () => {
    expect(termOffsets('😀 cache', ['cache'])).toEqual([[3, 8]]);
  });
});

interface FakeRegistry {
  entries: Map<string, { ranges: Range[] }>;
}

function installHighlights(): FakeRegistry {
  const registry: FakeRegistry = { entries: new Map() };
  const scope = globalThis as unknown as Record<string, unknown>;
  scope.CSS = {
    highlights: {
      set: (name: string, value: { ranges: Range[] }) => registry.entries.set(name, value),
      delete: (name: string) => registry.entries.delete(name),
    },
  };
  scope.Highlight = class {
    ranges: Range[];
    constructor(...ranges: Range[]) {
      this.ranges = ranges;
    }
  };
  return registry;
}

afterEach(() => {
  const scope = globalThis as unknown as Record<string, unknown>;
  delete scope.CSS;
  delete scope.Highlight;
});

function Page({ words }: { readonly words: readonly string[] }) {
  const ref = useRef<HTMLDivElement>(null);
  useTermHighlight(ref, words, 'markdown');
  return (
    <div ref={ref}>
      <h2>Rollback</h2>
      <p>
        Roll back <em>the rollout</em> first.
      </p>
    </div>
  );
}

describe('useTermHighlight', () => {
  it('registers one highlight over every hit, and removes it when the words go', () => {
    const registry = installHighlights();
    const view = render(<Page words={['roll']} />);
    const ranges = registry.entries.get(TERM_HIGHLIGHT)?.ranges ?? [];
    expect(ranges.map((range) => range.toString())).toEqual(['Roll', 'Roll', 'roll']);
    view.rerender(<Page words={[]} />);
    expect(registry.entries.has(TERM_HIGHLIGHT)).toBe(false);
  });

  it('does nothing where the API is missing', () => {
    expect(() => render(<Page words={['roll']} />)).not.toThrow();
  });
});
