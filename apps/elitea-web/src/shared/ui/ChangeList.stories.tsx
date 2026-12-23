import Box from '@mui/material/Box';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, within } from 'storybook/test';

import { ChangeList } from './ChangeList';

const meta = {
  title: 'shared/ui/ChangeList',
  component: ChangeList,
  parameters: { a11y: { test: 'error' } },
  args: {
    changes: [
      { op: 'add', path: '/tools/2', before: null, after: { name: 'search', enabled: true } },
      { op: 'replace', path: '/model/name', before: 'small', after: 'large' },
      { op: 'remove', path: '/welcome_message', before: 'Hello', after: null },
    ],
  },
  decorators: [
    (Story) => (
      <Box sx={{ maxWidth: '30rem' }}>
        <Story />
      </Box>
    ),
  ],
} satisfies Meta<typeof ChangeList>;

export default meta;
type Story = StoryObj<typeof meta>;

/** Text is shown as it is, an object as JSON. A removed value has only its path. */
export const Default: Story = {
  play: async ({ canvasElement }) => {
    const rows = within(canvasElement).getAllByRole('listitem');
    await expect(rows.map((row) => row.textContent)).toEqual([
      'add /tools/2: {"name":"search","enabled":true}',
      'replace /model/name: large',
      'remove /welcome_message',
    ]);
  },
};

/** A long value is cut at 160 characters, and a long word does not go out of the box. */
export const LongValue: Story = {
  args: { changes: [{ op: 'replace', path: '/instructions', before: '', after: 'x'.repeat(400) }] },
  play: async ({ canvasElement }) => {
    const row = within(canvasElement).getByRole('listitem');
    await expect(row).toHaveTextContent(`replace /instructions: ${'x'.repeat(157)}...`);
    await expect(row.scrollWidth).toBeLessThanOrEqual(row.clientWidth);
  },
};

export const NoChanges: Story = {
  args: { changes: [] },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByText('No changes.')).toBeVisible();
    await expect(canvas.queryByRole('list')).not.toBeInTheDocument();
  },
};
