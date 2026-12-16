/**
 * The page tree's states (issue 3984): an empty wiki is not a failed filter,
 * and a page opened from outside the tree opens its collapsed section.
 */
import { ThemeProvider } from '@mui/material/styles';
import { fireEvent, render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';

import { buildWikiTree } from '../lib/wikiTree';
import { WikiPageTree } from './WikiPageTree';

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

function tree(activeId: string | null, pages: string[], onOpen = vi.fn(), sizes?: Map<string, number>) {
  const built = buildWikiTree({ wikiId: 'w', pages, ...(sizes === undefined ? {} : { sizes }) });
  return (
    <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
      <WikiPageTree tree={built} activeId={activeId} onOpen={onOpen} />
    </ThemeProvider>
  );
}

const PAGES = ['w/wiki_pages/README.md', 'w/wiki_pages/arch/router.md', 'w/wiki_pages/arch/storage.md'];

describe('WikiPageTree', () => {
  it('does not say the filter matched nothing when the wiki has no pages', () => {
    render(tree(null, []));
    expect(screen.queryByTestId('wiki-tree-no-match')).toBeNull();
  });

  it('opens the section of a page opened from outside the tree on a big wiki', () => {
    // Over the auto-expand limit: only the open page's section starts open.
    const pages = Array.from({ length: 201 }, (_, i) => `w/wiki_pages/s${String(i % 3)}/p${String(i)}.md`);
    const view = render(tree('s0/p0', pages));
    expect(screen.queryByRole('treeitem', { name: 'P1' })).toBeNull();

    view.rerender(tree('s1/p1', pages));
    const row = screen.getByRole('treeitem', { name: 'P1' });
    expect(row).toHaveAttribute('aria-selected', 'true');
    expect(row).toHaveAttribute('tabindex', '0');
  });

  it('opens a page on click and collapses and expands a section on click', async () => {
    const user = userEvent.setup();
    const onOpen = vi.fn();
    render(tree('README', PAGES, onOpen));
    expect(screen.getByRole('treeitem', { name: 'Overview' })).toHaveAttribute('aria-current', 'page');

    await user.click(screen.getByRole('treeitem', { name: 'Storage' }));
    expect(onOpen).toHaveBeenCalledWith(expect.objectContaining({ id: 'arch/storage' }));

    const section = screen.getByRole('treeitem', { name: 'Arch' });
    expect(section).toHaveAttribute('aria-expanded', 'true');
    await user.click(section);
    expect(section).toHaveAttribute('aria-expanded', 'false');
    expect(screen.queryByRole('treeitem', { name: 'Storage' })).toBeNull();
    await user.click(section);
    expect(screen.getByRole('treeitem', { name: 'Storage' })).toBeInTheDocument();
  });

  it('moves with the keyboard: ArrowDown from the filter, arrows between rows, Left to collapse, Enter to open', async () => {
    const user = userEvent.setup();
    const onOpen = vi.fn();
    render(tree(null, PAGES, onOpen));
    const filter = screen.getByTestId('wiki-tree-filter');
    filter.focus();
    await user.keyboard('{ArrowDown}');
    expect(screen.getByRole('treeitem', { name: 'Overview' })).toHaveFocus();
    await user.keyboard('{ArrowDown}');
    const section = screen.getByRole('treeitem', { name: 'Arch' });
    expect(section).toHaveFocus();
    expect(section).toHaveAttribute('tabindex', '0');
    await user.keyboard('{ArrowLeft}');
    expect(section).toHaveAttribute('aria-expanded', 'false');
    await user.keyboard('{ArrowRight}{ArrowRight}{Enter}');
    expect(onOpen).toHaveBeenCalledWith(expect.objectContaining({ id: 'arch/router' }));
    // A key the tree does not use is left alone.
    await user.keyboard('x');
    expect(onOpen).toHaveBeenCalledTimes(1);
  });

  it('focuses the filter on /, but not while typing in another field', async () => {
    const user = userEvent.setup();
    render(
      <>
        <input aria-label="elsewhere" />
        {tree(null, PAGES)}
      </>,
    );
    const filter = screen.getByTestId('wiki-tree-filter');
    await user.keyboard('/');
    expect(filter).toHaveFocus();

    const elsewhere = screen.getByRole('textbox', { name: 'elsewhere' });
    elsewhere.focus();
    await user.keyboard('/');
    expect(elsewhere).toHaveFocus();
    expect(elsewhere).toHaveValue('/');
    // With a modifier, `/` is the browser's.
    fireEvent.keyDown(window, { key: '/', ctrlKey: true });
    expect(elsewhere).toHaveFocus();
  });

  it('filters, says when nothing matches, and leaves ArrowDown alone with no rows', async () => {
    const user = userEvent.setup();
    render(tree(null, PAGES));
    const filter = screen.getByTestId('wiki-tree-filter');
    await user.type(filter, 'zzz');
    expect(screen.getByTestId('wiki-tree-no-match')).toBeInTheDocument();
    await user.keyboard('{ArrowDown}');
    expect(filter).toHaveFocus();
    await user.clear(filter);
    await user.type(filter, 'stor');
    expect(screen.getAllByRole('treeitem').map((row) => row.textContent)).toEqual(['Arch', 'Storage']);
  });

  it('marks a failed page with a warning dot and a label that says so', () => {
    render(tree(null, PAGES, vi.fn(), new Map([['w/wiki_pages/arch/storage.md', 0]])));
    expect(screen.getByRole('treeitem', { name: 'Storage (failed)' })).toBeInTheDocument();
    expect(screen.getAllByTestId('wiki-tree-page-failed')).toHaveLength(1);
  });
});
