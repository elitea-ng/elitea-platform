import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, within } from 'storybook/test';

import { RestorePeopleTable } from './RestorePeopleTable';

const meta = {
  title: 'features/project-backup/RestorePeopleTable',
  component: RestorePeopleTable,
  parameters: { a11y: { test: 'error' } },
  args: {
    plan: {
      category: 'members',
      in_archive: true,
      selectable: true,
      selected_by_default: false,
      count: 3,
      people: [
        { email: 'ada@example.com', roles: ['editor'], action: 'add' },
        { email: 'bob@example.com', roles: ['viewer', 'editor'], action: 'already_member' },
        { email: 'eve@example.com', roles: ['admin'], action: 'person_not_confirmed' },
      ],
    },
  },
} satisfies Meta<typeof RestorePeopleTable>;

export default meta;
type Story = StoryObj<typeof meta>;

/** Each person, the roles, and what a restore does: added, or the reason it does not. */
export const People: Story = {
  play: async ({ canvasElement }) => {
    const table = within(canvasElement).getByTestId('restore-people');
    await expect(within(table).getByText('Will be added')).toBeInTheDocument();
    await expect(within(table).getByText('Left out: nobody confirmed the address of the account')).toBeInTheDocument();
  },
};

/** The server sends at most 500 people: the rest is said, not hidden. */
export const OverTheLimit: Story = {
  args: { plan: { ...meta.args.plan, count: 900 } },
  play: async ({ canvasElement }) => {
    await expect(within(canvasElement).getByText('The first 3 of 900 people are shown.')).toBeInTheDocument();
  },
};
