import { useState } from 'react';

import Button from '@mui/material/Button';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, userEvent, within } from 'storybook/test';

import { STORY_VARIANTS } from '@/test/storyVariants';
import { RowActions, formatDateTime, type GridTableColumn } from '@/shared/ui/grid-table';
import { SimpleSearchBar } from '@/shared/ui/SimpleSearchBar';

import { AdminTable } from './AdminTable';

/** The frame of every console list (issue 4789): bar, table and pager. */
interface Person {
  readonly id: string;
  readonly name: string;
  readonly role: string;
  readonly lastSeen: string;
}

const PEOPLE: readonly Person[] = Array.from({ length: 5 }, (_, index) => ({
  id: `p${String(index + 1)}`,
  name: ['Ada Lovelace', 'Grace Hopper', 'Alan Turing', 'Katherine Johnson', 'Margaret Hamilton'][index] ?? '',
  role: index === 0 ? 'Administrator' : 'Member',
  lastSeen: `2026-11-${String(10 + index)}T09:30:00Z`,
}));

const COLUMNS: readonly GridTableColumn<Person>[] = [
  { field: 'name', label: 'Name', width: 'minmax(10rem, 2fr)', sortable: true },
  { field: 'role', label: 'Role', width: '9rem', hideBelow: 520 },
  { field: 'lastSeen', label: 'Last seen', width: '11rem', render: (row) => formatDateTime(row.lastSeen) },
  {
    field: 'actions',
    label: 'Actions',
    width: '6rem',
    align: 'right',
    render: (row) => (
      <RowActions
        rowName={row.name}
        actions={[
          { kind: 'edit', onClick: () => undefined },
          { kind: 'delete', onClick: () => undefined },
        ]}
      />
    ),
  },
];

function Demo({
  rows = PEOPLE,
  isLoading = false,
}: {
  readonly rows?: readonly Person[];
  readonly isLoading?: boolean;
}) {
  const [offset, setOffset] = useState(0);
  const [query, setQuery] = useState('');
  return (
    <AdminTable
      label="People"
      columns={COLUMNS}
      rows={rows}
      getRowKey={(row) => row.id}
      isLoading={isLoading}
      emptyMessage="No people match."
      bar={{
        search: <SimpleSearchBar value={query} onChange={setQuery} placeholder="Search people" />,
        action: <Button variant="contained">Invite</Button>,
      }}
      pager={{ offset, pageSize: 2, shown: rows.length, total: 41, onOffset: setOffset, testId: 'people-pager' }}
    />
  );
}

const meta = {
  title: 'pages/admin/AdminTable',
  component: Demo,
  parameters: { a11y: { test: 'error' } },
  globals: { ...STORY_VARIANTS.dark },
} satisfies Meta<typeof Demo>;

export default meta;
type Story = StoryObj<typeof meta>;

export const WithBarAndPager: Story = {
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByRole('table', { name: 'People' })).toBeInTheDocument();
    await expect(canvas.getByRole('button', { name: 'Invite' })).toBeInTheDocument();
    await userEvent.click(canvas.getByRole('button', { name: 'Next' }));
    await expect(canvas.getByTestId('people-pager')).toBeInTheDocument();
  },
};

export const WithBarAndPagerLight: Story = { globals: { ...STORY_VARIANTS.light } };

export const Loading: Story = { args: { rows: [], isLoading: true } };

export const Empty: Story = { args: { rows: [] } };
