/**
 * The page tree's states (issue 3984): an empty wiki is not a failed filter,
 * and a page opened from outside the tree opens its collapsed section.
 */
import { ThemeProvider } from '@mui/material/styles';
import { render, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';

import { buildWikiTree } from '../lib/wikiTree';
import { WikiPageTree } from './WikiPageTree';

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

function tree(activeId: string | null, pages: string[]) {
  const built = buildWikiTree({ wikiId: 'w', pages });
  return (
    <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
      <WikiPageTree tree={built} activeId={activeId} onOpen={vi.fn()} />
    </ThemeProvider>
  );
}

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
});
