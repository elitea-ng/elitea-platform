import { useState } from 'react';

import { describe, expect, it, vi } from 'vitest';
import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';

import { renderWithQueryAndTheme } from '@/test/renderWithQueryAndTheme';

import { AdminPager } from './AdminPager';

const base = { pageSize: 50, testId: 'pager', onOffset: () => undefined } as const;

describe('AdminPager', () => {
  it('renders nothing when everything fits on the first page', () => {
    renderWithQueryAndTheme(<AdminPager {...base} offset={0} shown={20} total={20} />);
    expect(screen.queryByTestId('pager')).toBeNull();
    renderWithQueryAndTheme(<AdminPager {...base} offset={0} shown={50} total={50} onPageSize={() => undefined} />);
    expect(screen.queryByTestId('pager')).toBeNull();
  });

  it('shows the range of the page against the total', () => {
    renderWithQueryAndTheme(<AdminPager {...base} offset={50} shown={50} total={1801} />);
    expect(screen.getByTestId('pager')).toHaveTextContent('51–100 of 1801');
    expect(screen.getByRole('button', { name: 'Previous' })).toBeEnabled();
    expect(screen.getByRole('button', { name: 'Next' })).toBeEnabled();
  });

  it('disables Previous on the first page and Next on the last', () => {
    const { unmount } = renderWithQueryAndTheme(<AdminPager {...base} offset={0} shown={50} total={120} />);
    expect(screen.getByRole('button', { name: 'Previous' })).toBeDisabled();
    unmount();
    renderWithQueryAndTheme(<AdminPager {...base} offset={100} shown={20} total={120} />);
    expect(screen.getByRole('button', { name: 'Next' })).toBeDisabled();
  });

  it('asks for the next and the previous offset', async () => {
    const onOffset = vi.fn();
    renderWithQueryAndTheme(<AdminPager {...base} onOffset={onOffset} offset={50} shown={50} total={300} />);
    await userEvent.click(screen.getByRole('button', { name: 'Next' }));
    await userEvent.click(screen.getByRole('button', { name: 'Previous' }));
    expect(onOffset).toHaveBeenNthCalledWith(1, 100);
    expect(onOffset).toHaveBeenNthCalledWith(2, 0);
  });

  it('never runs the range past the total while the last page loads', () => {
    renderWithQueryAndTheme(<AdminPager {...base} offset={100} shown={50} total={120} />);
    expect(screen.getByTestId('pager')).toHaveTextContent('101–120 of 120');
  });

  it('without a total names the range alone and offers Next while full pages follow', () => {
    const { unmount } = renderWithQueryAndTheme(<AdminPager {...base} offset={50} shown={50} total={undefined} />);
    expect(screen.getByTestId('pager')).toHaveTextContent('51–100');
    expect(screen.getByTestId('pager')).not.toHaveTextContent('of');
    expect(screen.getByRole('button', { name: 'Next' })).toBeEnabled();
    unmount();
    const short = renderWithQueryAndTheme(<AdminPager {...base} offset={50} shown={10} total={undefined} />);
    expect(screen.getByRole('button', { name: 'Next' })).toBeDisabled();
    short.unmount();
    renderWithQueryAndTheme(<AdminPager {...base} offset={0} shown={10} total={undefined} />);
    expect(screen.queryByTestId('pager')).toBeNull();
  });

  it('offers no page-size choice unless the page handles it', () => {
    renderWithQueryAndTheme(<AdminPager {...base} offset={50} shown={50} total={300} />);
    expect(screen.queryByRole('combobox')).toBeNull();
  });

  it('changes the page size from the select', async () => {
    function Harness() {
      const [size, setSize] = useState(50);
      return <AdminPager {...base} pageSize={size} offset={0} shown={size} total={500} onPageSize={setSize} />;
    }
    renderWithQueryAndTheme(<Harness />);
    expect(screen.getByTestId('pager')).toHaveTextContent('1–50 of 500');
    await userEvent.click(screen.getByRole('combobox', { name: 'Rows per page' }));
    await userEvent.click(screen.getByRole('option', { name: '100' }));
    expect(screen.getByTestId('pager')).toHaveTextContent('1–100 of 500');
  });
});
