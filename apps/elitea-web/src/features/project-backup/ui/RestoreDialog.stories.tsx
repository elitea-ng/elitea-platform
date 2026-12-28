import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, userEvent, within } from 'storybook/test';

import { getGetProjectRestoreQueryKey } from '@/shared/api/generated/projects/projects';

import { BACKUP_READY, PREVIEW, PROJECT_ID, RESTORE_DONE, RESTORE_RUNNING } from '../testing/fixtures';
import { flowStub } from '../testing/flowStub';
import { RestoreDialog } from './RestoreDialog';

const meta = {
  title: 'features/project-backup/RestoreDialog',
  component: RestoreDialog,
  parameters: { a11y: { test: 'error' } },
  // The result of a restore has a button that writes, so it needs a query client.
  decorators: [
    (Story) => (
      <QueryClientProvider client={new QueryClient()}>
        <Story />
      </QueryClientProvider>
    ),
  ],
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

/** The server said the file is encrypted: only now the passphrase field shows. */
export const AsksForPassphrase: Story = {
  args: {
    flow: flowStub({
      source: { kind: 'file', file: new File(['x'], 'project.elitea-backup') },
      needsPassphrase: true,
      previewError: Object.assign(new Error('refused'), { code: 'backup.passphrase_required' }),
    }),
  },
  play: async ({ canvasElement }) => {
    await expect(within(canvasElement.ownerDocument.body).getByTestId('backup-passphrase-input')).toBeInTheDocument();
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

/** An uploaded file stays 24 hours; the person may delete it at once. */
export const UploadedFile: Story = {
  args: { flow: flowStub({ step: 'preview', preview: PREVIEW, source: { kind: 'file', file: new File(['x'], 'project.elitea-backup') } }) },
  play: async ({ canvasElement, args }) => {
    const dialog = within(canvasElement.ownerDocument.body);
    await userEvent.click(dialog.getByTestId('restore-discard-upload'));
    await expect(args.flow.discardUpload).toBeDefined();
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

/** The objects are in, a later part failed: the parts are named, there is no way to start again. */
export const Partial: Story = {
  args: {
    flow: flowStub({
      step: 'job',
      job: { ...RESTORE_DONE, state: 'partial', error_reason: 'restore_incomplete', failed_parts: [{ part: 'secrets', reason: 'backup.secrets_not_allowed' }] },
    }),
  },
  play: async ({ canvasElement }) => {
    const dialog = within(canvasElement.ownerDocument.body);
    await expect(dialog.getByTestId('restore-partial')).toHaveTextContent('Done, but these parts failed');
    await expect(dialog.getByTestId('restore-partial-parts')).toHaveTextContent('Passwords and keys');
    await expect(dialog.getByTestId('restore-result')).toBeInTheDocument();
    await expect(dialog.queryByTestId('restore-start')).toBeNull();
  },
};

/**
 * "Approve all" asks the restore again for the agents that wait, so it is
 * enabled once that read is there. The story holds the read in the cache; with
 * nothing in the cache the button is off, as it is on the page before the answer.
 */
export const Done: Story = {
  args: { flow: flowStub({ step: 'job', job: RESTORE_DONE }) },
  decorators: [
    (Story) => {
      const client = new QueryClient({ defaultOptions: { queries: { staleTime: Number.POSITIVE_INFINITY, retry: false } } });
      client.setQueryData(getGetProjectRestoreQueryKey(PROJECT_ID, RESTORE_DONE.id), RESTORE_DONE);
      return (
        <QueryClientProvider client={client}>
          <Story />
        </QueryClientProvider>
      );
    },
  ],
  play: async ({ canvasElement }) => {
    const dialog = within(canvasElement.ownerDocument.body);
    await expect(dialog.getByTestId('restore-result')).toBeInTheDocument();
    await expect(dialog.getByTestId('backup-reconnect-switched-off')).toHaveTextContent('1 webhook');
    await expect(dialog.getByTestId('restore-approve-all')).toBeEnabled();
    await expect(dialog.getByTestId('restore-done')).toHaveTextContent('Done');
  },
};

export const Failed: Story = {
  args: { flow: flowStub({ step: 'job', job: { ...RESTORE_RUNNING, state: 'failed', error_reason: 'backup.restore_failed' } }) },
  play: async ({ canvasElement }) => {
    await expect(within(canvasElement.ownerDocument.body).getByTestId('restore-failed')).toHaveTextContent('The restore failed.');
  },
};
