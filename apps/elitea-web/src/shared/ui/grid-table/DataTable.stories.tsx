import { useState } from 'react';

import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, userEvent, within } from 'storybook/test';

import { STORY_VARIANTS } from '@/test/storyVariants';

import { DataTable, type DataTableProps } from './DataTable';
import { RowActions } from './RowActions';
import { formatDateTime } from './format';
import type { GridTableColumn, GridTableSort } from './model';

/** The one table of the console (issue 4789): the states every page shows. */
interface Budget {
  readonly id: string;
  readonly name: string;
  readonly spent: number;
  readonly updated: string;
}

const ROWS: readonly Budget[] = [
  { id: 'b1', name: 'Research team', spent: 1240.5, updated: '2026-11-20T10:15:00Z' },
  {
    id: 'b2',
    name: 'Support assistants for the evaluation pipeline in staging',
    spent: 88,
    updated: '2026-10-02T08:00:00Z',
  },
  { id: 'b3', name: 'Delivery', spent: 15320.75, updated: '2026-11-25T16:45:00Z' },
];

const COLUMNS: readonly GridTableColumn<Budget>[] = [
  { field: 'name', label: 'Name', sortable: true, width: 'minmax(10rem, 2fr)' },
  {
    field: 'spent',
    label: 'Spent',
    sortable: true,
    width: '8rem',
    align: 'right',
    render: (row) => row.spent.toLocaleString('en-US', { style: 'currency', currency: 'USD' }),
  },
  {
    field: 'updated',
    label: 'Updated',
    width: '11rem',
    hideBelow: 520,
    render: (row) => formatDateTime(row.updated),
  },
  {
    field: 'actions',
    label: 'Actions',
    width: '6rem',
    align: 'right',
    render: (row) => (
      <RowActions
        rowName={row.name}
        actions={[
          { kind: 'delete', onClick: () => undefined },
          { kind: 'edit', onClick: () => undefined },
        ]}
      />
    ),
  },
];

function Demo({ selection, ...props }: Partial<DataTableProps<Budget>>) {
  const [sort, setSort] = useState<GridTableSort>({ field: 'name', direction: 'asc' });
  const [selected, setSelected] = useState<string[]>([]);
  return (
    <DataTable
      label="Budgets"
      columns={COLUMNS}
      rows={ROWS}
      getRowKey={(row) => row.id}
      sort={sort}
      onSort={(field) =>
        setSort((current) =>
          current.field === field && current.direction === 'asc'
            ? { field, direction: 'desc' }
            : { field, direction: 'asc' },
        )
      }
      selection={
        selection === undefined
          ? undefined
          : { ...selection, selectedKeys: selected, onChange: setSelected }
      }
      {...props}
    />
  );
}

const meta = {
  title: 'shared/ui/DataTable',
  component: Demo,
  parameters: { a11y: { test: 'error' } },
  globals: { ...STORY_VARIANTS.dark },
} satisfies Meta<typeof Demo>;

export default meta;
type Story = StoryObj<typeof meta>;

export const Filled: Story = {
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByRole('table', { name: 'Budgets' })).toBeInTheDocument();
    await expect(canvas.getByRole('columnheader', { name: 'Name' })).toHaveAttribute('aria-sort', 'ascending');
    await userEvent.click(canvas.getByRole('button', { name: 'Name' }));
    await expect(canvas.getByRole('columnheader', { name: 'Name' })).toHaveAttribute('aria-sort', 'descending');
    // The action names carry the row's name.
    await expect(canvas.getByRole('button', { name: 'Edit: Delivery' })).toBeInTheDocument();
  },
};

export const FilledLight: Story = { globals: { ...STORY_VARIANTS.light } };

export const Loading: Story = { args: { rows: [], isLoading: true } };

export const Empty: Story = {
  args: { rows: [], emptyMessage: 'No budgets yet.' },
  play: async ({ canvasElement }) => {
    await expect(within(canvasElement).getByText('No budgets yet.')).toBeInTheDocument();
  },
};

export const ErrorWithRetry: Story = {
  args: { rows: [], error: { message: 'The budgets could not be loaded.', onRetry: fn() } },
  play: async ({ canvasElement, args }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByRole('alert')).toHaveTextContent('The budgets could not be loaded.');
    await userEvent.click(canvas.getByRole('button', { name: 'Try again' }));
    await expect(args.error?.onRetry).toHaveBeenCalledTimes(1);
  },
};

export const SelectedRows: Story = {
  args: {
    selection: {
      selectedKeys: [],
      onChange: () => undefined,
      getLabel: (row) => `Select ${row.name}`,
      selectAllLabel: 'Select all budgets',
    },
  },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await userEvent.click(canvas.getByRole('checkbox', { name: 'Select Delivery' }));
    await expect(canvas.getByRole('checkbox', { name: 'Select Delivery' })).toBeChecked();
    await expect(canvas.getByRole('checkbox', { name: 'Select all budgets' })).toHaveAttribute(
      'data-indeterminate',
      'true',
    );
    // Two selected rows, one after the other: each keeps a plate of its own, off the rule between them.
    await userEvent.click(canvas.getByRole('checkbox', { name: /^Select Support assistants/ }));
    const rows = canvas.getAllByRole('row').filter((row) => row.getAttribute('aria-selected') === 'true');
    await expect(rows).toHaveLength(2);
    await expect(rows[0]?.nextElementSibling).toBe(rows[1]);
    for (const row of rows) {
      const plate = getComputedStyle(row, '::before');
      await expect(plate.top).toBe('2px');
      await expect(plate.bottom).toBe('2px');
      await expect(plate.borderTopLeftRadius).toBe('6px');
    }
  },
};

export const NarrowWindow: Story = {
  decorators: [
    (Story) => (
      <div style={{ width: 360 }}>
        <Story />
      </div>
    ),
  ],
  play: async ({ canvasElement }) => {
    // The Updated column leaves below its width; the name and actions stay.
    await expect(within(canvasElement).queryByRole('columnheader', { name: 'Updated' })).toBeNull();
  },
};
