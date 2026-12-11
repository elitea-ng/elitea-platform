import MenuItem from '@mui/material/MenuItem';
import TextField from '@mui/material/TextField';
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

  it('owns its gap and wraps without padding', () => {
    renderWithTheme(
      <FilterBar aria-label="Filters">
        <input aria-label="Search" />
      </FilterBar>,
    );
    const style = getComputedStyle(screen.getByRole('group'));
    expect(style.display).toBe('flex');
    expect(style.flexWrap).toBe('wrap');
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

  it.each([undefined, '', '  '])('uses the default label when the optional label is %j', (label) => {
    renderWithTheme(
      <FilterBar aria-label="Filters" clear={{ onClear: () => {}, label }}>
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

  it.each([
    <input key="input" aria-label="First control" />,
    <select key="select" aria-label="First control">
      <option>All</option>
    </select>,
    <textarea key="textarea" aria-label="First control" />,
    <button key="button" aria-label="First control" type="button">
      Apply
    </button>,
    <a key="tabindex" aria-label="First control" href="#filters" tabIndex={0}>
      Choose
    </a>,
  ])('focuses the first enabled control after removing the activated, focused clear button: %j', (control) => {
    const onClear = vi.fn();
    const controls = (
      <>
        <input aria-label="Disabled" disabled />
        <div>{control}</div>
        <input aria-label="Last" />
      </>
    );
    const { rerender } = renderWithTheme(
      <FilterBar aria-label="Filters" clear={{ onClear }}>
        {controls}
      </FilterBar>,
    );
    const button = screen.getByRole('button', { name: 'Clear filters' });
    button.focus();
    expect(button).toHaveFocus();
    fireEvent.click(button);
    expect(onClear).toHaveBeenCalledExactlyOnceWith();
    rerender(<FilterBar aria-label="Filters">{controls}</FilterBar>);
    expect(screen.queryByRole('button', { name: 'Clear filters' })).toBeNull();
    expect(screen.getByLabelText('First control')).toHaveFocus();
  });

  it.each([
    <input key="disabled" aria-label="Skipped" disabled />,
    <input key="tabindex" aria-label="Skipped" tabIndex={-1} />,
    // oxlint-disable-next-line jsx-a11y/no-aria-hidden-on-focusable -- This fixture checks focus recovery past a hidden control.
    <input key="aria-hidden" aria-label="Skipped" aria-hidden="true" />,
    <input key="hidden" aria-label="Skipped" type="hidden" />,
    <div key="hidden-wrapper" hidden>
      <input aria-label="Skipped" />
    </div>,
    <div key="inert-wrapper" inert>
      <input aria-label="Skipped" />
    </div>,
  ])('skips controls outside the keyboard focus order: %j', (skipped) => {
    const controls = (
      <>
        {skipped}
        <input aria-label="First control" />
      </>
    );
    const { rerender } = renderWithTheme(
      <FilterBar aria-label="Filters" clear={{ onClear: () => {} }}>
        {controls}
      </FilterBar>,
    );
    const button = screen.getByRole('button', { name: 'Clear filters' });
    button.focus();
    fireEvent.click(button);
    rerender(<FilterBar aria-label="Filters">{controls}</FilterBar>);
    expect(screen.getByRole('textbox', { name: 'First control' })).toHaveFocus();
  });

  it('focuses the combobox of the first MUI select after clearing filters', () => {
    const controls = (
      <>
        <TextField select label="Person" value="all">
          <MenuItem value="all">All</MenuItem>
        </TextField>
        <input aria-label="Last" />
      </>
    );
    const { rerender } = renderWithTheme(
      <FilterBar aria-label="Access history filters" clear={{ onClear: () => {} }}>
        {controls}
      </FilterBar>,
    );
    const button = screen.getByRole('button', { name: 'Clear filters' });
    button.focus();
    fireEvent.click(button);
    rerender(<FilterBar aria-label="Access history filters">{controls}</FilterBar>);
    expect(screen.getByRole('combobox', { name: 'Person' })).toHaveFocus();
  });

  it('keeps focus when a mouse click removes the clear button without focusing it', () => {
    const controls = (
      <>
        <input aria-label="First" />
        <input aria-label="Last" />
      </>
    );
    const { rerender } = renderWithTheme(
      <FilterBar aria-label="Filters" clear={{ onClear: () => {} }}>
        {controls}
      </FilterBar>,
    );
    const last = screen.getByRole('textbox', { name: 'Last' });
    last.focus();
    fireEvent.click(screen.getByRole('button', { name: 'Clear filters' }));
    rerender(<FilterBar aria-label="Filters">{controls}</FilterBar>);
    expect(last).toHaveFocus();
  });

  it('keeps the focus request armed while the activated clear button remains for a render', () => {
    const clear = { onClear: () => {} };
    const controls = <input aria-label="Search" />;
    const { rerender } = renderWithTheme(
      <FilterBar aria-label="Filters" clear={clear}>
        {controls}
      </FilterBar>,
    );
    const button = screen.getByRole('button', { name: 'Clear filters' });
    button.focus();
    fireEvent.click(button);
    rerender(
      <FilterBar aria-label="Filters" clear={clear}>
        {controls}
      </FilterBar>,
    );
    expect(button).toHaveFocus();
    rerender(<FilterBar aria-label="Filters">{controls}</FilterBar>);
    expect(screen.getByRole('textbox', { name: 'Search' })).toHaveFocus();
  });

  it('drops the focus request when focus moves on before the clear button leaves', () => {
    const controls = (
      <>
        <input aria-label="First" />
        <input aria-label="Last" />
      </>
    );
    const { rerender } = renderWithTheme(
      <FilterBar aria-label="Filters" clear={{ onClear: () => {} }}>
        {controls}
      </FilterBar>,
    );
    const button = screen.getByRole('button', { name: 'Clear filters' });
    button.focus();
    fireEvent.click(button);
    const last = screen.getByRole('textbox', { name: 'Last' });
    last.focus();
    rerender(<FilterBar aria-label="Filters">{controls}</FilterBar>);
    expect(last).toHaveFocus();
  });

  it('does not move focus into a field after a pointer tap on the clear button', () => {
    const controls = <input aria-label="Search" />;
    const { rerender } = renderWithTheme(
      <FilterBar aria-label="Filters" clear={{ onClear: () => {} }}>
        {controls}
      </FilterBar>,
    );
    const button = screen.getByRole('button', { name: 'Clear filters' });
    button.focus();
    fireEvent.click(button, { detail: 1 });
    rerender(<FilterBar aria-label="Filters">{controls}</FilterBar>);
    expect(screen.getByRole('textbox', { name: 'Search' })).not.toHaveFocus();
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
