import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, userEvent, within } from 'storybook/test';

import { BACKUP_READY, PREVIEW, RESTORE_DONE, RESTORE_RUNNING } from '../testing/fixtures';
import { flowStub } from '../testing/flowStub';
import { RestoreDialog } from './RestoreDialog';

const meta = {
  title: 'features/project-backup/RestoreDialog',
  component: RestoreDialog,
  parameters: { a11y: { test: 'error' } },
  args: { open: true, onClose: fn(), flow: flowStub() },
} satisfies Meta<typeof RestoreDialog>;

export default meta;
type Story = StoryObj<typeof meta>;

/** Step 1: no file yet, so the preview cannot be asked for. */
export const ChooseAFile: Story = {
  play: async ({ canvasElement }) => {
    const dialog = within(canvasElement.ownerDocument.body);
    await expect(dialog.getByTestId('restore-source-none')).toBeInTheDocument();
    await expect(dialog.getByTestId('restore-preview-button')).toBeDisabled();
  },
};

export const KeptBackup: Story = {
  args: { flow: flowStub({ source: { kind: 'kept', backup: BACKUP_READY } }) },
  play: async ({ canvasElement, args }) => {
    const dialog = within(canvasElement.ownerDocument.body);
    await userEvent.click(dialog.getByTestId('restore-preview-button'));
    await expect(args.flow.runPreview).toBeDefined();
  },
};

export const WrongPassphrase: Story = {
  args: {
    flow: flowStub({
      source: { kind: 'file', file: new File(['x'], 'project.elitea-backup') },
      previewError: new Error('refused'),
    }),
  },
  play: async ({ canvasElement }) => {
    await expect(within(canvasElement.ownerDocument.body).getByTestId('backup-fault')).toHaveTextContent('The file could not be read. Nothing was written.');
  },
};

/** Step 2: what is created, renamed and left out, and what must be connected again. */
export const Preview: Story = {
  args: { flow: flowStub({ step: 'preview', preview: PREVIEW }) },
  play: async ({ canvasElement }) => {
    const dialog = within(canvasElement.ownerDocument.body);
    await expect(dialog.getByTestId('restore-objects')).toBeInTheDocument();
    await expect(dialog.getByText('Support agent becomes Support agent (restored)')).toBeInTheDocument();
    await expect(dialog.getByRole('checkbox', { name: 'Chats' })).toBeDisabled();
    await expect(dialog.getByTestId('backup-reconnect')).toBeInTheDocument();
    await expect(dialog.getByTestId('restore-start')).toBeEnabled();
  },
};

export const NewProjectNotAllowed: Story = {
  args: {
    flow: flowStub({
      step: 'preview',
      mode: 'this_project',
      preview: { ...PREVIEW, targets: { new_project_allowed: false, this_project_allowed: true, this_project_additive_only: true } },
    }),
  },
  play: async ({ canvasElement }) => {
    const dialog = within(canvasElement.ownerDocument.body);
    await expect(dialog.getByRole('radio', { name: 'A new project' })).toBeDisabled();
    await expect(dialog.getByTestId('restore-target-new-reason')).toBeInTheDocument();
  },
};

export const NothingChosen: Story = {
  args: { flow: flowStub({ step: 'preview', preview: PREVIEW, selected: new Set(), canStart: false }) },
  play: async ({ canvasElement }) => {
    await expect(within(canvasElement.ownerDocument.body).getByTestId('restore-start')).toBeDisabled();
  },
};

/** Step 3: the progress, with Cancel while the definitions are not yet written. */
export const Running: Story = {
  args: { flow: flowStub({ step: 'job', job: RESTORE_RUNNING, busy: true }) },
  play: async ({ canvasElement }) => {
    const dialog = within(canvasElement.ownerDocument.body);
    await expect(dialog.getByTestId('restore-progress')).toBeInTheDocument();
    await expect(dialog.getByTestId('restore-cancel')).toBeEnabled();
  },
};

export const Done: Story = {
  args: { flow: flowStub({ step: 'job', job: RESTORE_DONE }) },
  play: async ({ canvasElement }) => {
    const dialog = within(canvasElement.ownerDocument.body);
    await expect(dialog.getByTestId('restore-result')).toBeInTheDocument();
    await expect(dialog.getByTestId('backup-reconnect-webhooks')).toBeInTheDocument();
    await expect(dialog.getByTestId('restore-done')).toHaveTextContent('Done');
  },
};

export const Failed: Story = {
  args: { flow: flowStub({ step: 'job', job: { ...RESTORE_RUNNING, state: 'failed', error_reason: 'backup.restore_failed' } }) },
  play: async ({ canvasElement }) => {
    await expect(within(canvasElement.ownerDocument.body).getByTestId('restore-failed')).toHaveTextContent('The restore failed.');
  },
};
