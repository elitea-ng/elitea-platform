import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, within } from 'storybook/test';

import { FeedStates } from './NotificationsFeed';

type Feed = Parameters<typeof FeedStates>[0]['feed'];

/*
 * The Notifications page when the list is empty: the first-run words, and the
 * words for a search or kind that matches nothing. The feed is the part of the
 * hook's answer this component reads.
 */
const empty = (narrowed: boolean): Feed =>
  ({ query: { isError: false, isPending: false }, groups: [], narrowed }) as unknown as Feed;

const meta = { title: 'Features/Notifications/Feed states', component: FeedStates } satisfies Meta<typeof FeedStates>;
export default meta;
type Story = StoryObj<typeof meta>;

export const PageEmpty: Story = {
  args: { feed: empty(false) },
  play: async ({ canvasElement }) => {
    await expect(await within(canvasElement).findByText('No notifications yet')).toBeVisible();
  },
};

export const NothingMatches: Story = {
  args: { feed: empty(true) },
  play: async ({ canvasElement }) => {
    await expect(await within(canvasElement).findByText('Nothing matches')).toBeVisible();
  },
};
