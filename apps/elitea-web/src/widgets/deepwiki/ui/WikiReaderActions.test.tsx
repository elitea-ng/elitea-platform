/**
 * Which reader actions a wiki offers (issue 3994): the peek for a repository
 * source only, regenerate on the newest version only and never mid-run.
 */
import { fireEvent, render, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { ReaderActionsContext } from '../model/readerActions';
import { RegeneratePageButton } from './RegeneratePageButton';
import { readerActionsFor } from './WikiReaderActions';

const WIKI = { wiki_version_id: 'V2', commit_hash: 'abc' };
const REPOSITORY = { code_toolkit: 42 };
const FOLDER = { artifact_configuration: { bucket: 'docs', prefix: 'handbook' } };

describe('readerActionsFor', () => {
  it('offers both on the newest version of a repository wiki', () => {
    const regeneratePage = vi.fn().mockResolvedValue(undefined);
    const open = vi.fn();
    const actions = readerActionsFor(
      { settings: REPOSITORY, wiki: WIKI, newest: true, run: { running: false, regeneratePage } },
      open,
    );
    actions.regenerate?.('w/versions/V2/wiki_pages/a.md');
    expect(regeneratePage).toHaveBeenCalledWith('w/versions/V2/wiki_pages/a.md', 'V2');
    actions.peek?.({ kind: 'file', source: 'code', path: 'src/a.py', startLine: 1 });
    actions.peek?.({ kind: 'file', source: 'code', path: '' });
    actions.peek?.({ kind: 'wiki_page', page: 'x' });
    expect(open).toHaveBeenCalledTimes(1);
  });

  it('offers no regenerate on an older version or mid-run, and no peek for a folder', () => {
    const regeneratePage = vi.fn();
    expect(
      readerActionsFor(
        { settings: REPOSITORY, wiki: WIKI, newest: false, run: { running: false, regeneratePage } },
        vi.fn(),
      ).regenerate,
    ).toBeUndefined();
    expect(
      readerActionsFor(
        { settings: REPOSITORY, wiki: WIKI, newest: true, run: { running: true, regeneratePage } },
        vi.fn(),
      ).regenerate,
    ).toBeUndefined();
    expect(
      readerActionsFor({ settings: FOLDER, wiki: WIKI, newest: true, run: { running: false, regeneratePage } }, vi.fn())
        .peek,
    ).toBeUndefined();
    expect(
      readerActionsFor(
        { settings: undefined, wiki: WIKI, newest: true, run: { running: false, regeneratePage } },
        vi.fn(),
      ).regenerate,
    ).toBeUndefined();
  });
});

describe('RegeneratePageButton', () => {
  it('regenerates the page it names, and is absent when the reader may not', () => {
    const regenerate = vi.fn();
    const { unmount } = render(
      <ReaderActionsContext.Provider value={{ regenerate }}>
        <RegeneratePageButton pageKey="w/a.md" failed />
      </ReaderActionsContext.Provider>,
    );
    fireEvent.click(screen.getByTestId('wiki-page-regenerate'));
    expect(regenerate).toHaveBeenCalledWith('w/a.md');
    expect(screen.getByTestId('wiki-page-regenerate')).toHaveTextContent('Regenerate this page');
    unmount();
    render(<RegeneratePageButton pageKey="w/a.md" />);
    expect(screen.queryByTestId('wiki-page-regenerate')).toBeNull();
  });
});
