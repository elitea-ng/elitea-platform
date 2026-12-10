import { ThemeProvider, type Theme } from '@mui/material/styles';
import { fireEvent, screen, within } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '../lib/testTheme';
import { FilterBar } from '.';

describe('FilterBar', () => {
  it('names the group and keeps the controls in reading order', () => {
    renderWithTheme(
      <FilterBar aria-label="Access history filters" data-testid="filters">
        <input aria-label="Person" />
        <input aria-label="Kind" />
        <input aria-label="From" type="date" />
      </FilterBar>,
    );
    const group = screen.getByRole('group', { name: 'Access history filters' });
    expect(group).toBe(screen.getByTestId('filters'));
    expect(Array.from(group.children, (child) => child.getAttribute('aria-label'))).toEqual(['Person', 'Kind', 'From']);
    expect(
      within(group)
        .getAllByRole('textbox')
        .map((field) => field.getAttribute('aria-label')),
    ).toEqual(['Person', 'Kind']);
    expect(within(group).queryByRole('button')).toBeNull();
  });

  it('owns its gap, wraps, and fills the available width without padding', () => {
    renderWithTheme(
      <FilterBar aria-label="Filters">
        <input aria-label="Search" />
      </FilterBar>,
    );
    const style = getComputedStyle(screen.getByRole('group'));
    expect(style.display).toBe('flex');
    expect(style.flexWrap).toBe('wrap');
    expect(style.width).toBe('100%');
    // The theme keeps the spacing variable in jsdom: 0.75rem at comfortable density.
    expect(style.gap).toBe('calc(1.5 * var(--el-spacing))');
    expect(style.paddingTop).toBe('0');
    expect(style.paddingRight).toBe('0');
    expect(style.paddingBottom).toBe('0');
    expect(style.paddingLeft).toBe('0');
  });

  it.each([
    [undefined, 'center', '0px'],
    ['center', 'center', '0px'],
    ['start', 'flex-start', '4px'],
  ] as const)('renders align=%j with the matching button offset', (align, alignment, marginTop) => {
    // jsdom loses variable margins when ButtonBase expands its margin shorthand.
    // Resolve only the spacing variable. Keep the real component and theme overrides.
    renderWithTheme(
      <ThemeProvider theme={(theme: Theme) => ({ ...theme, vars: { ...theme.vars, spacing: '0.5rem' } })}>
        <FilterBar aria-label="Filters" align={align} clear={{ onClear: () => {} }}>
          <input aria-label="Search" />
        </FilterBar>
      </ThemeProvider>,
    );
    expect(getComputedStyle(screen.getByRole('group')).alignItems).toBe(alignment);
    expect(getComputedStyle(screen.getByRole('button', { name: 'Clear filters' })).marginTop).toBe(marginTop);
  });

  it('appends a small text button and calls onClear once without an event', () => {
    const onClear = vi.fn();
    renderWithTheme(
      <FilterBar aria-label="Filters" clear={{ onClear, 'data-testid': 'clear' }}>
        <input aria-label="Search" />
      </FilterBar>,
    );
    const button = screen.getByRole('button', { name: 'Clear filters' });
    expect(button).toBe(screen.getByTestId('clear'));
    expect(button.tagName).toBe('BUTTON');
    expect(button).toHaveAttribute('type', 'button');
    expect(button).toHaveClass('MuiButton-sizeSmall', 'MuiButton-text');
    expect(screen.getByRole('group').lastElementChild).toBe(button);
    fireEvent.click(button);
    expect(onClear).toHaveBeenCalledTimes(1);
    expect(onClear).toHaveBeenCalledWith();
  });

  it('keeps the clear label supplied by the caller', () => {
    renderWithTheme(
      <FilterBar aria-label="Filters" clear={{ onClear: () => {}, label: 'Show all entries' }}>
        <input aria-label="Person" />
      </FilterBar>,
    );
    expect(screen.getByRole('button', { name: 'Show all entries' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Clear filters' })).toBeNull();
  });

  it('uses the default label when the optional label is undefined', () => {
    renderWithTheme(
      <FilterBar aria-label="Filters" clear={{ onClear: () => {}, label: undefined }}>
        <input aria-label="Search" />
      </FilterBar>,
    );
    expect(screen.getByRole('button', { name: 'Clear filters' })).toBeInTheDocument();
  });

  it.each([null, false, ''])('adds no wrapper for a conditional child %j', (child) => {
    renderWithTheme(<FilterBar aria-label="Filters">{child}</FilterBar>);
    expect(screen.getByRole('group')).toBeEmptyDOMElement();
  });

  it('adds the clear button without replacing a focused control', () => {
    const { rerender } = renderWithTheme(
      <FilterBar aria-label="Filters">
        <input aria-label="Search" />
      </FilterBar>,
    );
    const field = screen.getByRole('textbox', { name: 'Search' });
    field.focus();
    rerender(
      <FilterBar aria-label="Filters" clear={{ onClear: () => {} }}>
        <input aria-label="Search" />
      </FilterBar>,
    );
    expect(field).toHaveFocus();
    expect(screen.getByRole('group').lastElementChild).toBe(screen.getByRole('button'));
  });

  it('requires a group name and keeps layout out of the public API', () => {
    const unnamed = (
      // @ts-expect-error The group name is required.
      <FilterBar>
        <input aria-label="Search" />
      </FilterBar>
    );
    const gap = (
      // @ts-expect-error The component owns its spacing.
      <FilterBar aria-label="Filters" gap={2}>
        Controls
      </FilterBar>
    );
    const sx = (
      // @ts-expect-error The component owns its styles.
      <FilterBar aria-label="Filters" sx={{ p: 2 }}>
        Controls
      </FilterBar>
    );
    const className = (
      // @ts-expect-error The component owns its styles.
      <FilterBar aria-label="Filters" className="filters">
        Controls
      </FilterBar>
    );
    expect([unnamed, gap, sx, className]).toHaveLength(4);
  });
});
