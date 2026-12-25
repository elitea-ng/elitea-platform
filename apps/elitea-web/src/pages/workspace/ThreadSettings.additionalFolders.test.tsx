/** Thread settings › Additional folders: the list, Remove, "Add folder…" (pick, confirm, add), and where it is read-only. */
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { AdditionalFoldersIpcProvider } from '@/features/additional-folders';
import { WorkspaceIpcProvider } from '@/features/workspace';
import type { AdditionalFoldersIpc } from '@/shared/desktop/additionalFoldersIpc';
import { createFakeAdditionalFoldersIpc, fakeAdditionalFolders, fakeFolder } from '@/shared/desktop/additionalFoldersIpc.fake';
import { WorkspaceIpcError } from '@/shared/desktop/workspaceIpc';
import { createFakeWorkspaceIpc } from '@/shared/desktop/workspaceIpc.fake';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';
import { testTimeout } from '@/test/timeouts';

import { ThreadSettings } from './ThreadSettings';

const TWO = fakeAdditionalFolders({ folders: [fakeFolder('/src/lib'), fakeFolder('/src/gone', { active: false, inactive_reason: 'missing' })] });

function mount(ipc: AdditionalFoldersIpc, local = true): void {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const models = { editing: null, edit: vi.fn(), overrideOf: () => undefined, choose: vi.fn() };
  renderWithTheme(
    <QueryClientProvider client={client}>
      <WorkspaceIpcProvider ipc={createFakeWorkspaceIpc({ workspaces: [] })}>
        <AdditionalFoldersIpcProvider ipc={ipc}>
          <ThreadSettings workspaceId="w1" projectId={'00000042-0000-4000-8001-000000000000'} local={local} workspace={null} agents={[]} models={models as never} modelsOffered={false} meters={null} onStepsError={vi.fn()} />
        </AdditionalFoldersIpcProvider>
      </WorkspaceIpcProvider>
    </QueryClientProvider>,
  );
}

const row = () => within(screen.getByTestId('thread-settings-additional-folders'));

describe('Thread settings › Additional folders', { timeout: testTimeout(20_000) }, () => {
  it('lists the folders, says which is not in use, and removes one', async () => {
    const ipc = createFakeAdditionalFoldersIpc([TWO]);
    const user = userEvent.setup({ delay: null });
    mount(ipc);
    expect(await row().findByText('/src/lib')).toBeInTheDocument();
    expect(row().getByText('Not in use: the folder is missing.')).toBeInTheDocument();
    await user.click(row().getByRole('button', { name: 'Remove /src/lib' }));
    await vi.waitFor(() => expect(row().queryByText('/src/lib')).toBeNull());
    expect(ipc.calls.removed).toEqual([{ workspaceId: 'w1', path: '/src/lib' }]);
  });

  it('adds: the host picks, the dialog confirms, the token is sent', async () => {
    const ipc = createFakeAdditionalFoldersIpc();
    const user = userEvent.setup({ delay: null });
    mount(ipc);
    expect(await row().findByTestId('additional-folders-none')).toHaveTextContent('None');
    await user.click(row().getByRole('button', { name: 'Add folder…' }));
    const dialog = await screen.findByTestId('add-folder-dialog');
    expect(dialog).toHaveTextContent('Allow this folder to work with /Users/me/code/shared-lib?');
    expect(ipc.calls.added).toEqual([]);
    await user.click(within(dialog).getByTestId('add-folder-dialog-confirm'));
    expect(await row().findByText('/Users/me/code/shared-lib')).toBeInTheDocument();
    await vi.waitFor(() => expect(screen.queryByTestId('add-folder-dialog')).toBeNull());
    expect(ipc.calls.picked).toEqual(['w1']);
    expect(ipc.calls.added).toEqual([{ workspaceId: 'w1', token: 'pick-1', confirmationVersion: 1 }]);
  });

  it('adds nothing when the dialog is cancelled', async () => {
    const ipc = createFakeAdditionalFoldersIpc();
    const user = userEvent.setup({ delay: null });
    mount(ipc);
    await user.click(await screen.findByRole('button', { name: 'Add folder…' }));
    await user.click(within(await screen.findByTestId('add-folder-dialog')).getByRole('button', { name: 'Cancel' }));
    await vi.waitFor(() => expect(screen.queryByTestId('add-folder-dialog')).toBeNull());
    expect(ipc.calls.added).toEqual([]);
  });

  it('asks nothing when the person cancels the folder picker', async () => {
    const ipc = createFakeAdditionalFoldersIpc();
    ipc.nextPick = null;
    const user = userEvent.setup({ delay: null });
    mount(ipc);
    await user.click(await screen.findByRole('button', { name: 'Add folder…' }));
    await vi.waitFor(() => expect(ipc.calls.picked).toEqual(['w1']));
    expect(screen.queryByTestId('add-folder-dialog')).toBeNull();
  });

  it('shows why the host refused the chosen folder', async () => {
    const ipc = createFakeAdditionalFoldersIpc();
    ipc.pick = () => Promise.reject(new WorkspaceIpcError('folder_refused', 'a folder inside the workspace cannot be added'));
    const user = userEvent.setup({ delay: null });
    mount(ipc);
    await user.click(await screen.findByRole('button', { name: 'Add folder…' }));
    expect(await row().findByRole('alert')).toHaveTextContent('a folder inside the workspace cannot be added');
  });

  it('is read-only in a task worktree, with its folder’s list', async () => {
    mount(createFakeAdditionalFoldersIpc([{ ...TWO, inherited_from: 'root', editable: false }]));
    expect(await row().findByText('/src/lib')).toBeInTheDocument();
    expect(row().getByTestId('additional-folders-inherited')).toHaveTextContent('uses the list of the folder it was made from');
    expect(row().queryByRole('button')).toBeNull();
  });

  it('is read-only while the policy turns Local work off', async () => {
    const folders = [fakeFolder('/src/lib', { active: false })];
    mount(createFakeAdditionalFoldersIpc([fakeAdditionalFolders({ folders, editable: false, allowed_by_policy: false })]));
    expect(await row().findByTestId('additional-folders-policy')).toHaveTextContent('turned Local work off');
    expect(row().getByText('Not in use.')).toBeInTheDocument();
    expect(row().queryByRole('button')).toBeNull();
  });

  it('says that a settings file changed outside the app cleared the list, and reads again on the host’s event', async () => {
    const ipc = createFakeAdditionalFoldersIpc([TWO]);
    mount(ipc);
    expect(await row().findByText('/src/lib')).toBeInTheDocument();
    ipc.change(fakeAdditionalFolders({ cleared_by: 'tamper' }));
    expect(await row().findByTestId('additional-folders-tamper')).toHaveTextContent('changed outside the app');
    expect(row().queryByText('/src/lib')).toBeNull();
  });

  it('offers no more folders at the maximum', async () => {
    mount(createFakeAdditionalFoldersIpc([{ ...TWO, max_folders: 2 }]));
    expect(await row().findByRole('button', { name: 'Add folder…' })).toBeDisabled();
    expect(row().getByTestId('additional-folders-full')).toHaveTextContent('at most 2 additional folders');
  });

  it('has no row for a thread that does not run here', () => {
    mount(createFakeAdditionalFoldersIpc([TWO]), false);
    expect(screen.queryByTestId('thread-settings-additional-folders')).toBeNull();
  });
});
