import Box from '@mui/material/Box';
import MenuItem from '@mui/material/MenuItem';
import TextField from '@mui/material/TextField';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { fn } from 'storybook/test';

import { SimpleSearchBar } from '../SimpleSearchBar';
import { FilterBar } from '.';

const onChange = fn();
const onClear = fn();

function Controls({ active = false, help = false }: { readonly active?: boolean; readonly help?: boolean }) {
  return (
    <>
      <Box sx={{ width: '14rem' }}>
        <SimpleSearchBar
          value={active ? 'Release' : ''}
          onChange={onChange}
          aria-label="Search entries"
          placeholder="Search entries"
        />
      </Box>
      <TextField
        select
        size="small"
        label="Kind"
        value={active ? 'run' : 'all'}
        onChange={onChange}
        sx={{ width: '10rem' }}
      >
        <MenuItem value="all">All</MenuItem>
        <MenuItem value="run">Run</MenuItem>
      </TextField>
      <TextField
        select
        size="small"
        label="Person"
        value="all"
        onChange={onChange}
        helperText={help ? 'Includes former members' : undefined}
        sx={{ width: '12rem' }}
      >
        <MenuItem value="all">All people</MenuItem>
        <MenuItem value="current">Current members</MenuItem>
      </TextField>
      <TextField
        type="date"
        size="small"
        label="From"
        value={active ? '2026-12-01' : ''}
        onChange={onChange}
        slotProps={{ inputLabel: { shrink: true } }}
        sx={{ width: '11rem' }}
      />
    </>
  );
}

const meta = {
  title: 'shared/ui/FilterBar',
  component: FilterBar,
  parameters: { a11y: { test: 'error' } },
  decorators: [
    (Story) => (
      <Box sx={{ width: '64rem', maxWidth: '100%' }}>
        <Story />
      </Box>
    ),
  ],
  args: { 'aria-label': 'Entry filters', children: <Controls /> },
} satisfies Meta<typeof FilterBar>;

export default meta;
type Story = StoryObj<typeof meta>;

export const Rest: Story = {};
export const Active: Story = { args: { children: <Controls active />, clear: { onClear } } };
export const HelpLine: Story = { args: { children: <Controls active help />, align: 'start', clear: { onClear } } };
export const Narrow: Story = {
  args: { children: <Controls active />, clear: { onClear } },
  render: (args) => (
    <Box sx={{ width: '24rem', maxWidth: '100%' }}>
      <FilterBar {...args} />
    </Box>
  ),
};
export const SingleControl: Story = {
  args: {
    children: <SimpleSearchBar value="" onChange={onChange} aria-label="Search entries" placeholder="Search entries" />,
  },
};
