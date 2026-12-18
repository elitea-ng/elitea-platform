/**
 * In-text code chips open the code peek (issue 3994 L1): a plain click is
 * the peek's, a modified click stays the browser's.
 */
import { useLayoutEffect, useRef } from 'react';

import { fireEvent, render, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { ReaderActionsContext } from '../model/readerActions';
import { citationHtml, type CitationSource } from './citationMarkup';
import { citationsByHref, useCodePeekChips } from './useCodePeekChips';

const WIKI: CitationSource = { repository: 'acme/notes', provider_type: 'github', commit_hash: 'abc1234' };
const MARKDOWN = 'The upload is in <code_source: src/storage.py:L3-L5>.';

function Page({ markdown }: { readonly markdown: string }): React.JSX.Element {
  const ref = useRef<HTMLDivElement>(null);
  useCodePeekChips(ref, markdown, WIKI);
  // The chip as the reader writes it: HTML, not a React element.
  useLayoutEffect(() => {
    const [citation] = citationsByHref(markdown, WIKI).values();
    if (ref.current !== null && citation !== undefined) ref.current.innerHTML = citationHtml(citation, WIKI);
  }, [markdown]);
  return <div ref={ref} />;
}

describe('useCodePeekChips', () => {
  it('maps a chip href back to its citation', () => {
    const [entry] = citationsByHref(MARKDOWN, WIKI).entries();
    expect(entry?.[0]).toContain('github.com/acme/notes/blob/abc1234/src/storage.py');
    expect(entry?.[1]).toMatchObject({ kind: 'file', path: 'src/storage.py', startLine: 3, endLine: 5 });
  });

  it('opens the peek on a plain click and leaves a modified click to the browser', () => {
    const peek = vi.fn();
    render(
      <ReaderActionsContext.Provider value={{ peek }}>
        <Page markdown={MARKDOWN} />
      </ReaderActionsContext.Provider>,
    );
    const chip = screen.getByText(/src\/storage\.py/);
    fireEvent.click(chip, { metaKey: true });
    expect(peek).not.toHaveBeenCalled();
    fireEvent.click(chip);
    expect(peek).toHaveBeenCalledWith(expect.objectContaining({ path: 'src/storage.py', startLine: 3 }));
  });

  it('does nothing without a peek', () => {
    render(<Page markdown={MARKDOWN} />);
    const event = fireEvent.click(screen.getByText(/src\/storage\.py/));
    expect(event).toBe(true);
  });
});
