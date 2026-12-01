import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { createFakeAdditionalFoldersIpc } from '@/shared/desktop/additionalFoldersIpc.fake';
import { WorkspaceIpcError } from '@/shared/desktop/workspaceIpc';
import { testTimeout } from '@/test/timeouts';

import { ADDITIONAL_FOLDERS_CONFIRMATION_VERSION } from '../model/folderCopy';
import { AddFolderDialog } from './AddFolderDialog';
import { renderWithFolders } from './additionalFoldersTestKit';

const PICKED = { token: 'pick-1', path: '/Users/me/code/shared-lib', confirmation_version: 1 };

describe('AddFolderDialog', { timeout: testTimeout(20_000) }, () => {
  it('names the folder, says what reading means, and sends the token with the text version', async () => {
    const ipc = createFakeAdditionalFoldersIpc();
    const onClose = vi.fn();
    const user = userEvent.setup({ delay: null });
    renderWithFolders(<AddFolderDialog workspaceId="w1" picked={PICKED} onClose={onClose} />, ipc);
    expect(screen.getByRole('heading', { name: 'Allow this folder to work with /Users/me/code/shared-lib?' })).toBeInTheDocument();
    const statements = within(screen.getByTestId('add-folder-dialog-statements')).getAllByRole('listitem');
    expect(statements[0]).toHaveTextContent('Its file tools cannot create, change or delete files there.');
    expect(statements[1]).toHaveTextContent('runs as you');
    await user.click(screen.getByTestId('add-folder-dialog-confirm'));
    await vi.waitFor(() => expect(onClose).toHaveBeenCalled());
    expect(ipc.calls.added).toEqual([{ workspaceId: 'w1', token: 'pick-1', confirmationVersion: ADDITIONAL_FOLDERS_CONFIRMATION_VERSION }]);
  });

  it('grants nothing on Cancel', async () => {
    const ipc = createFakeAdditionalFoldersIpc();
    const onClose = vi.fn();
    const user = userEvent.setup({ delay: null });
    renderWithFolders(<AddFolderDialog workspaceId="w1" picked={PICKED} onClose={onClose} />, ipc);
    await user.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(onClose).toHaveBeenCalled();
    expect(ipc.calls.added).toEqual([]);
  });

  it.each([
    ['Escape', async (user: ReturnType<typeof userEvent.setup>) => user.keyboard('{Escape}')],
    ['Close', async (user: ReturnType<typeof userEvent.setup>) => user.click(screen.getByRole('button', { name: 'Close' }))],
  ])('grants nothing on %s, and the dialog is named by its title', async (_how, dismiss) => {
    const ipc = createFakeAdditionalFoldersIpc();
    const onClose = vi.fn();
    const user = userEvent.setup({ delay: null });
    renderWithFolders(<AddFolderDialog workspaceId="w1" picked={PICKED} onClose={onClose} />, ipc);
    expect(screen.getByRole('dialog', { name: 'Allow this folder to work with /Users/me/code/shared-lib?' })).toBeInTheDocument();
    await dismiss(user);
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(ipc.calls.added).toEqual([]);
  });

  it('stays open while Allow is in flight: Cancel and Close are off, Escape is ignored, and a refusal is shown', async () => {
    const ipc = createFakeAdditionalFoldersIpc();
    let refuse: (error: Error) => void = () => {};
    ipc.add = () =>
      new Promise((_resolve, reject) => {
        refuse = reject;
      });
    const onClose = vi.fn();
    const user = userEvent.setup({ delay: null });
    renderWithFolders(<AddFolderDialog workspaceId="w1" picked={PICKED} onClose={onClose} />, ipc);
    await user.click(screen.getByTestId('add-folder-dialog-confirm'));
    await vi.waitFor(() => expect(screen.getByRole('button', { name: 'Cancel' })).toBeDisabled());
    expect(screen.getByRole('button', { name: 'Close' })).toBeDisabled();
    expect(screen.getByTestId('add-folder-dialog-confirm')).toBeDisabled();
    await user.keyboard('{Escape}');
    expect(onClose).not.toHaveBeenCalled();
    refuse(new WorkspaceIpcError('pick_expired', 'expired'));
    expect(await screen.findByRole('alert')).toHaveTextContent('This choice expired.');
    expect(onClose).not.toHaveBeenCalled();
    expect(screen.getByRole('button', { name: 'Cancel' })).toBeEnabled();
  });

  it.each([
    ['confirmation_outdated', 'This confirmation is out of date for the desktop app.'],
    ['pick_expired', 'This choice expired.'],
    ['folder_refused', 'the home folder itself cannot be added'],
  ])('shows the refusal %s and stays open', async (code, shown) => {
    const ipc = createFakeAdditionalFoldersIpc();
    ipc.add = () => Promise.reject(new WorkspaceIpcError(code, 'the home folder itself cannot be added'));
    const onClose = vi.fn();
    const user = userEvent.setup({ delay: null });
    renderWithFolders(<AddFolderDialog workspaceId="w1" picked={PICKED} onClose={onClose} />, ipc);
    await user.click(screen.getByTestId('add-folder-dialog-confirm'));
    expect(await screen.findByRole('alert')).toHaveTextContent(shown);
    expect(onClose).not.toHaveBeenCalled();
  });
});
