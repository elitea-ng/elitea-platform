import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, within } from 'storybook/test';

import { PREVIEW } from '../testing/fixtures';
import { ReconnectListView } from './ReconnectListView';

const meta = {
  title: 'features/project-backup/ReconnectListView',
  component: ReconnectListView,
  parameters: { a11y: { test: 'error' } },
  args: { reconnect: PREVIEW.reconnect },
} satisfies Meta<typeof ReconnectListView>;

export default meta;
type Story = StoryObj<typeof meta>;

export const Groups: Story = {
  args: {
    reconnect: {
      ...PREVIEW.reconnect,
      secret_names: ['GITHUB_TOKEN'],
      enter_again: ['vault key'],
      models_missing: ['gpt-x'],
      needs_indexing: ['Docs toolkit'],
      members_not_found: ['jane@example.com'],
    },
  },
  play: async ({ canvasElement }) => {
    const list = within(canvasElement).getByTestId('backup-reconnect');
    await expect(within(list).getByText('GitHub: token')).toBeInTheDocument();
    await expect(within(list).getByText('jane@example.com')).toBeInTheDocument();
  },
};

export const NothingToConnect: Story = {
  args: { reconnect: {} },
  play: async ({ canvasElement }) => {
    await expect(within(canvasElement).getByTestId('backup-reconnect-empty')).toBeInTheDocument();
  },
};
