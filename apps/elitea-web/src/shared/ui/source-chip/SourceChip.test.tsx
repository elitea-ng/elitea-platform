import { ThemeProvider } from '@mui/material/styles';
import { fireEvent, render, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';

import { SourceChipList, type SourceChipModel } from './SourceChip';

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

function show(sources: readonly SourceChipModel[], caption?: boolean) {
  return render(
    <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
      <SourceChipList sources={sources} {...(caption === undefined ? {} : { caption })} />
    </ThemeProvider>,
  );
}

describe('SourceChipList', () => {
  it('renders nothing for no sources', () => {
    const { container } = show([]);
    expect(container.querySelector('[data-testid="source-chip-list"]')).toBeNull();
  });

  it('draws an external link, an in-app link, a button and a focusable label', () => {
    const onClick = vi.fn();
    show([
      { id: 'a', kind: 'code', label: 'a.go', href: 'https://github.com/x/y' },
      { id: 'b', kind: 'wiki', label: 'page', href: '/deepwiki/00000001-0000-4000-8001-000000000000?page=p', internal: true },
      { id: 'c', kind: 'entity', label: 'Thing', onClick },
      { id: 'd', kind: 'code', label: 'plain.go', tooltip: 'plain.go' },
    ]);
    expect(screen.getByText('Sources')).toBeVisible();
    const external = screen.getByText('a.go').closest('a');
    expect(external?.getAttribute('href')).toBe('https://github.com/x/y');
    expect(external?.getAttribute('target')).toBe('_blank');
    expect(external?.getAttribute('rel')).toContain('noopener');
    const internal = screen.getByText('page').closest('a');
    expect(internal?.getAttribute('href')).toBe('/deepwiki/00000001-0000-4000-8001-000000000000?page=p');
    expect(internal?.getAttribute('target')).toBeNull();
    fireEvent.click(screen.getByText('Thing'));
    expect(onClick).toHaveBeenCalledOnce();
    expect(screen.getByText('plain.go').closest('[tabindex]')?.getAttribute('tabindex')).toBe('0');
    expect(screen.getByText('plain.go').closest('a')).toBeNull();
  });

  it('can hide the caption', () => {
    show([{ id: 'a', kind: 'file', label: 'f' }], false);
    expect(screen.queryByText('Sources')).toBeNull();
  });
});
