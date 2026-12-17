/** Snippets (issue 3988): ~160 characters around the first hit, every hit marked, ellipses where cut. */
import { describe, expect, it } from 'vitest';

import { buildSnippet, hitSpans } from './snippet';

const text = (parts: readonly { text: string }[]) => parts.map((part) => part.text).join('');
const marks = (parts: readonly { text: string; mark: boolean }[]) => parts.filter((part) => part.mark).map((part) => part.text);

describe('hitSpans', () => {
  it('finds words at word starts only, as prefixes, through accents', () => {
    expect(hitSpans('Router and reroute', ['rout'])).toEqual([{ start: 0, end: 4 }]);
    expect(hitSpans('Le Résumé', ['resume'])).toEqual([{ start: 3, end: 9 }]);
  });

  it('merges overlapping hits', () => {
    expect(hitSpans('Routing', ['rout', 'routing'])).toEqual([{ start: 0, end: 7 }]);
  });
});

describe('buildSnippet', () => {
  it('marks every hit of a short text and adds no ellipsis', () => {
    const parts = buildSnippet('The router routes requests.', ['rout']);
    expect(text(parts)).toBe('The router routes requests.');
    expect(marks(parts)).toEqual(['rout', 'rout']);
  });

  it('cuts a long text around the first hit, on word boundaries, with ellipses', () => {
    const filler = 'lorem ipsum dolor sit amet '.repeat(20);
    const parts = buildSnippet(`${filler}the needle is here ${filler}`, ['needle']);
    const shown = text(parts);
    expect(shown.startsWith('… ')).toBe(true);
    expect(shown.endsWith(' …')).toBe(true);
    expect(shown.length).toBeLessThanOrEqual(170);
    expect(marks(parts)).toEqual(['needle']);
  });

  it('shows the start of the text when nothing matches', () => {
    const parts = buildSnippet('Nothing to see here', ['absent']);
    expect(text(parts)).toBe('Nothing to see here');
    expect(marks(parts)).toEqual([]);
  });
});
