import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { createFakeAdditionalFoldersIpc, fakeAdditionalFolders, fakeFolder } from '@/shared/desktop/additionalFoldersIpc.fake';
import { WorkspaceIpcError } from '@/shared/desktop/workspaceIpc';
import { testTimeout } from '@/test/timeouts';

import { AdditionalFoldersList } from './AdditionalFoldersList';
import { renderWithFolders } from './additionalFoldersTestKit';

const granted = () =>
  createFakeAdditionalFoldersIpc([fakeAdditionalFolders({ folders: [fakeFolder('/src/lib'), fakeFolder('/src/old', { active: false, inactive_reason: 'moved' })] })], {
    w1: { name: 'repo', path: '/src/repo' },
  });

describe('AdditionalFoldersList (Settings › Additional folders)', { timeout: testTimeout(20_000) }, () => {
  it('lists each folder with its additional folders, and removes one', async () => {
    const ipc = granted();
    const user = userEvent.setup({ delay: null });
    renderWithFolders(<AdditionalFoldersList />, ipc);
    const repo = await screen.findByTestId('additional-folders-of-w1');
    expect(within(repo).getByRole('heading', { name: 'repo' })).toBeInTheDocument();
    expect(repo).toHaveTextContent('/src/repo');
    expect(repo).toHaveTextContent('Not in use: the folder was moved or replaced.');
    await user.click(within(repo).getByRole('button', { name: 'Remove /src/lib' }));
    await vi.waitFor(() => expect(within(screen.getByTestId('additional-folders-of-w1')).queryByText('/src/lib')).toBeNull());
    expect(ipc.calls.removed).toEqual([{ workspaceId: 'w1', path: '/src/lib' }]);
  });

  it('says when no folder has any', async () => {
    renderWithFolders(<AdditionalFoldersList />, createFakeAdditionalFoldersIpc());
    expect(await screen.findByTestId('additional-folders-empty')).toHaveTextContent('No folder has additional folders.');
  });

  it('shows a refused removal and keeps the entry', async () => {
    const ipc = granted();
    ipc.remove = () => Promise.reject(new WorkspaceIpcError('folders_not_allowed', 'local work is off'));
    const user = userEvent.setup({ delay: null });
    renderWithFolders(<AdditionalFoldersList />, ipc);
    await user.click(await screen.findByRole('button', { name: 'Remove /src/lib' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('Your organisation’s policy does not allow changes to additional folders here.');
    expect(screen.getByText('/src/lib')).toBeInTheDocument();
  });
});
