import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, userEvent, within } from 'storybook/test';

import { OPTIONS_ALL, OPTIONS_TODAY } from '../testing/fixtures';
import { CreateBackupDialog } from './CreateBackupDialog';

const meta = {
  title: 'features/project-backup/CreateBackupDialog',
  component: CreateBackupDialog,
  parameters: { a11y: { test: 'error' } },
  args: {
    open: true,
    onClose: fn(),
    onSubmit: fn(),
    options: OPTIONS_TODAY,
    optionsError: undefined,
    submitting: false,
    submitError: undefined,
  },
} satisfies Meta<typeof CreateBackupDialog>;

export default meta;
type Story = StoryObj<typeof meta>;

/** The server of today: chats, members, history and passwords are shown, closed, each with its reason. */
export const Today: Story = {
  play: async ({ canvasElement, args }) => {
    const dialog = within(canvasElement.ownerDocument.body);
    await expect(dialog.getByRole('checkbox', { name: 'Definitions and skill files' })).toBeDisabled();
    await expect(dialog.getByRole('checkbox', { name: 'Agent memory' })).toBeChecked();
    await expect(dialog.getByRole('checkbox', { name: 'Chats' })).toBeDisabled();
    await expect(dialog.getByTestId('backup-category-chats-note')).toHaveTextContent('Not available yet on this server.');
    await expect(dialog.getByTestId('backup-category-secrets-note')).toBeInTheDocument();
    await expect(dialog.getByTestId('backup-passphrase-warning')).toHaveTextContent('cannot be recovered');
    await userEvent.click(dialog.getByRole('button', { name: 'Start backup' }));
    await expect(args.onSubmit).toHaveBeenCalledWith({ categories: ['definitions', 'agent_memory'] });
  },
};

/** Every category on offer: passwords and keys need the passphrase, typed twice. */
export const SecretsNeedAPassphrase: Story = {
  args: { options: OPTIONS_ALL },
  play: async ({ canvasElement, args }) => {
    const dialog = within(canvasElement.ownerDocument.body);
    await userEvent.click(dialog.getByRole('checkbox', { name: 'Passwords and keys' }));
    const start = dialog.getByRole('button', { name: 'Start backup' });
    await expect(start).toBeDisabled();
    await userEvent.type(dialog.getByTestId('backup-passphrase-input'), 'a long enough passphrase');
    await userEvent.type(dialog.getByTestId('backup-passphrase-confirm'), 'a long enough passphrase');
    await expect(start).toBeEnabled();
    await userEvent.click(start);
    await expect(args.onSubmit).toHaveBeenCalledWith({
      categories: ['definitions', 'agent_memory', 'secrets'],
      passphrase: 'a long enough passphrase',
    });
  },
};

export const Starting: Story = { args: { submitting: true } };

export const Loading: Story = {
  args: { options: undefined },
  play: async ({ canvasElement }) => {
    await expect(within(canvasElement.ownerDocument.body).getByTestId('backup-create-loading')).toBeInTheDocument();
  },
};

export const OptionsFailed: Story = {
  args: { options: undefined, optionsError: new Error('network') },
  play: async ({ canvasElement }) => {
    await expect(within(canvasElement.ownerDocument.body).getByTestId('backup-fault')).toHaveTextContent('The options of a backup could not be loaded.');
  },
};
