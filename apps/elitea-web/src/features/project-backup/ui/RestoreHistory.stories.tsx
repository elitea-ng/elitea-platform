import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, userEvent, within } from 'storybook/test';

import { PROJECT_ID, RESTORE_DONE, RESTORE_RUNNING } from '../testing/fixtures';
import { RestoreHistory } from './RestoreHistory';

const FAILED = { ...RESTORE_DONE, id: '00000000-0000-4000-8000-000000000302', state: 'failed', error_reason: 'backup.restore_failed' } as const;

// RESTORE_DONE is RESTORE_RUNNING after it ended, so they share an id; a list holds each job once.
const RUNNING = { ...RESTORE_RUNNING, id: '00000000-0000-4000-8000-000000000303' } as const;

const meta = {
  title: 'features/project-backup/RestoreHistory',
  component: RestoreHistory,
  parameters: { a11y: { test: 'error' } },
  args: { projectId: PROJECT_ID, restores: [RESTORE_DONE, FAILED, RUNNING], names: new Map(), isLoading: false, error: undefined, onOpen: fn() },
} satisfies Meta<typeof RestoreHistory>;

export default meta;
type Story = StoryObj<typeof meta>;

/** A finished, a failed and a running restore; Open hands the row to the result dialog. */
export const Rows: Story = {
  play: async ({ canvasElement, args }) => {
    const row = within(canvasElement).getByTestId(`restore-history-row-${RESTORE_DONE.id}`);
    await expect(within(row).getByText('Objects made: 16')).toBeInTheDocument();
    await userEvent.click(within(row).getByTestId('restore-history-open'));
    await expect(args.onOpen).toHaveBeenCalledWith(RESTORE_DONE);
  },
};

export const Empty: Story = {
  args: { restores: [] },
  play: async ({ canvasElement }) => {
    await expect(within(canvasElement).getByText('No restore has been made in this project yet.')).toBeInTheDocument();
  },
};

export const LoadFailed: Story = {
  args: { restores: [], error: { message: 'The restores could not be loaded.', onRetry: fn() } },
};
