import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, userEvent, within } from 'storybook/test';

import { STORY_VARIANTS } from '@/test/storyVariants';

import { BACKUP_FAILED, BACKUP_READY, BACKUP_RUNNING } from '../testing/fixtures';
import { BackupList } from './BackupList';

const meta = {
  title: 'features/project-backup/BackupList',
  component: BackupList,
  parameters: { a11y: { test: 'error' } },
  args: {
    backups: [BACKUP_READY, BACKUP_RUNNING, BACKUP_FAILED],
    names: new Map([[BACKUP_READY.created_by, 'Ada Lovelace']]),
    canDownload: true,
    canRestore: true,
    isLoading: false,
    error: undefined,
    emptyMessage: 'There is no backup yet. Choose Back up to make one.',
    actions: { onDownload: fn(), onRestore: fn(), onCancel: fn(), onDelete: fn(), onDetails: fn() },
  },
} satisfies Meta<typeof BackupList>;

export default meta;
type Story = StoryObj<typeof meta>;

/** A ready, a running and a failed backup: each row has the actions that fit its state. */
export const States: Story = {
  globals: STORY_VARIANTS.light,
  play: async ({ canvasElement, args }) => {
    const canvas = within(canvasElement);
    const ready = canvas.getByTestId(`backup-row-${BACKUP_READY.id}`);
    await userEvent.click(within(ready).getByTestId('backup-action-download'));
    await expect(args.actions.onDownload).toHaveBeenCalledWith(BACKUP_READY);
    await expect(within(canvas.getByTestId(`backup-row-${BACKUP_RUNNING.id}`)).getByTestId('backup-action-cancel')).toBeEnabled();
    await expect(within(canvas.getByTestId(`backup-row-${BACKUP_RUNNING.id}`)).queryByTestId('backup-action-delete')).toBeNull();
    await expect(canvas.getByText(/could not be checked for passwords and keys/)).toBeInTheDocument();
  },
};

export const ViewOnly: Story = {
  args: { canDownload: false, canRestore: false },
  play: async ({ canvasElement }) => {
    const ready = within(canvasElement).getByTestId(`backup-row-${BACKUP_READY.id}`);
    await expect(within(ready).queryByTestId('backup-action-download')).toBeNull();
    await expect(within(ready).queryByTestId('backup-action-restore')).toBeNull();
  },
};

export const Empty: Story = {
  args: { backups: [] },
  play: async ({ canvasElement }) => {
    await expect(within(canvasElement).getByText('There is no backup yet. Choose Back up to make one.')).toBeInTheDocument();
  },
};

export const Loading: Story = { args: { backups: [], isLoading: true } };

export const LoadFailed: Story = {
  args: { backups: [], error: { message: 'The backups could not be loaded.', onRetry: fn() } },
  play: async ({ canvasElement, args }) => {
    await userEvent.click(within(canvasElement).getByRole('button', { name: 'Try again' }));
    await expect(args.error?.onRetry).toHaveBeenCalled();
  },
};

export const Rtl: Story = { globals: STORY_VARIANTS.rtl };
