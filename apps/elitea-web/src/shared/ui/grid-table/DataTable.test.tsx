import { fireEvent, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '../lib/testTheme';
import { DataTable, RowActions, formatDateTime, formatNumber, orderRowActions, type GridTableColumn } from '.';

interface Row {
  readonly id: string;
  readonly name: string;
  readonly count: number;
}

const ROWS: readonly Row[] = [
  { id: 'a', name: 'Alpha', count: 1200 },
  { id: 'b', name: 'Beta', count: 3 },
];

const COLUMNS: readonly GridTableColumn<Row>[] = [
  { field: 'name', label: 'Name', sortable: true },
  { field: 'count', label: 'Count', align: 'right', render: (row) => formatNumber(row.count) },
  { field: 'note', label: 'Note', hideBelow: 600, render: () => 'note' },
];

const rowKey = (row: Row): string => row.id;

function table(props: Partial<Parameters<typeof DataTable<Row>>[0]> = {}) {
  return <DataTable columns={COLUMNS} rows={ROWS} getRowKey={rowKey} label="Things" data-testid="things" {...props} />;
}

describe('DataTable', () => {
  it('is a named table with column headers and one row per item', () => {
    renderWithTheme(table());
    expect(screen.getByRole('table', { name: 'Things' })).toBeInTheDocument();
    expect(screen.getAllByRole('columnheader').map((cell) => cell.textContent)).toEqual(['Name', 'Count', 'Note']);
    expect(screen.getAllByRole('row')).toHaveLength(3);
  });

  it('gives each cell the id <table>-column-value-<field>, which the visual specs mask by', () => {
    renderWithTheme(table());
    const cells = screen.getAllByTestId('things-column-value-count');
    expect(cells).toHaveLength(ROWS.length);
    expect(cells[0]?.tagName).toBe('TD');
    expect(document.querySelectorAll('[data-testid$="-column-value-count"]')).toHaveLength(ROWS.length);
  });

  it('names a remove action Remove and keeps it apart from Delete', () => {
    renderWithTheme(
      <RowActions
        rowName="Research team"
        actions={[
          { kind: 'delete', onClick: () => undefined },
          { kind: 'remove', onClick: () => undefined },
          { kind: 'edit', onClick: () => undefined },
        ]}
      />,
    );
    expect(screen.getByRole('button', { name: 'Remove: Research team' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Delete: Research team' })).toBeInTheDocument();
    expect(screen.getAllByRole('button').map((button) => button.getAttribute('aria-label')?.split(':')[0])).toEqual(['Edit', 'Delete', 'Remove']);
  });

  it('announces the sort and asks the page to sort', async () => {
    const onSort = vi.fn();
    renderWithTheme(table({ sort: { field: 'name', direction: 'desc' }, onSort }));
    expect(screen.getByRole('columnheader', { name: 'Name' })).toHaveAttribute('aria-sort', 'descending');
    await userEvent.click(screen.getByRole('button', { name: 'Name' }));
    expect(onSort).toHaveBeenCalledWith('name');
  });

  it('shows the empty message in place of the table', () => {
    renderWithTheme(table({ rows: [], emptyMessage: 'No things' }));
    expect(screen.getByText('No things')).toBeInTheDocument();
    expect(screen.queryByRole('table')).toBeNull();
  });

  it('shows the loading message in place of the table', () => {
    renderWithTheme(table({ isLoading: true }));
    expect(screen.getByText('Loading...')).toBeInTheDocument();
    expect(screen.queryByRole('table')).toBeNull();
  });

  it('shows the error with Try again', async () => {
    const onRetry = vi.fn();
    renderWithTheme(table({ error: { message: 'Could not load', onRetry } }));
    expect(screen.getByRole('alert')).toHaveTextContent('Could not load');
    await userEvent.click(screen.getByRole('button', { name: 'Try again' }));
    expect(onRetry).toHaveBeenCalledTimes(1);
  });

  it('selects rows and the whole page, and keeps keys of other pages', async () => {
    const onChange = vi.fn();
    renderWithTheme(
      table({
        selection: {
          selectedKeys: ['z'],
          onChange,
          getLabel: (row) => `Select ${row.name}`,
          selectAllLabel: 'Select all',
        },
      }),
    );
    await userEvent.click(screen.getByRole('checkbox', { name: 'Select Alpha' }));
    expect(onChange).toHaveBeenLastCalledWith(['z', 'a']);
    await userEvent.click(screen.getByRole('checkbox', { name: 'Select all' }));
    expect(onChange).toHaveBeenLastCalledWith(['z', 'a', 'b']);
  });

  it('disables the box of a row the caller marks as not selectable', async () => {
    const onChange = vi.fn();
    renderWithTheme(
      table({
        selection: {
          selectedKeys: [],
          onChange,
          isSelectable: (row) => row.id !== 'a',
          getLabel: (row) => `Select ${row.name}`,
          selectAllLabel: 'Select all',
        },
      }),
    );
    expect(screen.getByRole('checkbox', { name: 'Select Alpha' })).toBeDisabled();
    expect(screen.getByRole('checkbox', { name: 'Select Beta' })).toBeEnabled();
    await userEvent.click(screen.getByRole('checkbox', { name: 'Select all' }));
    expect(onChange).toHaveBeenLastCalledWith(['b']);
  });

  it('opens a row by click and by keyboard, but not from its action button', async () => {
    const onRowClick = vi.fn();
    const onEdit = vi.fn();
    const withActions: readonly GridTableColumn<Row>[] = [
      ...COLUMNS,
      {
        field: 'actions',
        label: 'Actions',
        render: (row) => <RowActions rowName={row.name} actions={[{ kind: 'edit', onClick: onEdit }]} />,
      },
    ];
    renderWithTheme(table({ columns: withActions, onRowClick, getRowTestId: (row) => `row-${row.id}` }));
    fireEvent.keyDown(screen.getByTestId('row-a'), { key: 'Enter' });
    expect(onRowClick).toHaveBeenCalledWith(ROWS[0]);
    await userEvent.click(screen.getByRole('button', { name: 'Edit: Beta' }));
    expect(onEdit).toHaveBeenCalledTimes(1);
    expect(onRowClick).toHaveBeenCalledTimes(1);
  });

  it('marks a muted row', () => {
    renderWithTheme(table({ isRowMuted: (row) => row.id === 'b', getRowTestId: (row) => `row-${row.id}` }));
    expect(screen.getByTestId('row-b')).toHaveAttribute('data-muted', 'true');
    expect(screen.getByTestId('row-a')).not.toHaveAttribute('data-muted');
  });
});

describe('RowActions', () => {
  it('puts the dangerous actions last and names every button after the row', () => {
    const noop = (): void => undefined;
    const ordered = orderRowActions([
      { kind: 'delete', onClick: noop },
      { kind: 'edit', onClick: noop },
      { kind: 'custom', label: 'Suspend', icon: null, danger: true, onClick: noop },
      { kind: 'open', onClick: noop },
    ]);
    expect(ordered.map((action) => action.kind)).toEqual(['edit', 'open', 'delete', 'custom']);
    renderWithTheme(
      <RowActions
        rowName="Alpha"
        actions={[
          { kind: 'delete', onClick: noop },
          { kind: 'edit', onClick: noop },
        ]}
      />,
    );
    const names = within(document.body)
      .getAllByRole('button')
      .map((button) => button.getAttribute('aria-label'));
    expect(names).toEqual(['Edit: Alpha', 'Delete: Alpha']);
  });
});

describe('cell text', () => {
  it('formats a date once, leaves a bad one as it came and an empty one empty', () => {
    expect(formatDateTime('2026-12-27T09:05:00Z')).toMatch(/2026/);
    expect(formatDateTime('not a date')).toBe('not a date');
    expect(formatDateTime(null)).toBe('');
  });

  it('groups digits and leaves nothing for a missing number', () => {
    expect(formatNumber(1200)).toBe((1200).toLocaleString());
    expect(formatNumber(undefined)).toBe('');
  });
});
