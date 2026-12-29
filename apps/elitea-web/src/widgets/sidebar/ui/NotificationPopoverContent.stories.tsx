import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, within } from 'storybook/test';

import { Empty } from './NotificationPopoverContent';

/* The bell's panel with nothing in it: up to date under Unread, no history under All. */
const meta = { title: 'Widgets/Sidebar/Notification panel empty', component: Empty } satisfies Meta<typeof Empty>;
export default meta;
type Story = StoryObj<typeof meta>;

export const UnreadEmpty: Story = {
  args: { filter: 'unread' },
  play: async ({ canvasElement }) => {
    await expect(await within(canvasElement).findByText('No new notifications right now')).toBeVisible();
  },
};

export const AllEmpty: Story = {
  args: { filter: 'all' },
  play: async ({ canvasElement }) => {
    await expect(await within(canvasElement).findByText('No notifications yet')).toBeVisible();
  },
};
