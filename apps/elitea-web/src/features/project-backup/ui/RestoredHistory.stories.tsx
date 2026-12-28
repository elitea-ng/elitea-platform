import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, userEvent, within } from 'storybook/test';

import { PROJECT_ID } from '../testing/fixtures';
import { RestoredHistoryButton } from './RestoredHistory';

const meta = {
  title: 'features/project-backup/RestoredHistory',
  component: RestoredHistoryButton,
  parameters: { a11y: { test: 'error' } },
  decorators: [
    (Story) => (
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { enabled: false, retry: false } } })}>
        <Story />
      </QueryClientProvider>
    ),
  ],
  args: { projectId: PROJECT_ID },
} satisfies Meta<typeof RestoredHistoryButton>;

export default meta;
type Story = StoryObj<typeof meta>;

/** The dialog says first that this is history only; the list loads under it. */
export const Opened: Story = {
  play: async ({ canvasElement }) => {
    await userEvent.click(within(canvasElement).getByTestId('restored-history-open'));
    const dialog = within(canvasElement.ownerDocument.body);
    await expect(dialog.getByTestId('restored-history-notice')).toHaveTextContent('cannot be resumed or run again');
  },
};
