import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { AdminToolbar } from './AdminToolbar';

describe('AdminToolbar', () => {
  it('puts the search first, then the filters, then the actions, and wraps', () => {
    renderWithTheme(
      <AdminToolbar
        search={<input aria-label="search" />}
        filters={<select aria-label="filter" />}
        actions={<button type="button">act</button>}
      />,
    );
    const bar = screen.getByTestId('admin-toolbar');
    expect(getComputedStyle(bar).flexWrap).toBe('wrap');
    const order = [...bar.querySelectorAll('input, select, button')].map((node) => node.tagName);
    expect(order).toEqual(['INPUT', 'SELECT', 'BUTTON']);
    // The one width of every search field, shrinking to the window and never past it.
    const slot = screen.getByLabelText('search').parentElement as HTMLElement;
    expect(getComputedStyle(slot).flex).toContain('20rem');
    expect(getComputedStyle(slot).maxWidth).toBe('100%');
  });

  it('draws nothing when there is nothing to put in it', () => {
    renderWithTheme(<AdminToolbar />);
    expect(screen.queryByTestId('admin-toolbar')).not.toBeInTheDocument();
  });
});
