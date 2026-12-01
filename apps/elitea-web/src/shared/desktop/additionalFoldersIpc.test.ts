import { afterEach, describe, expect, it, vi } from 'vitest';

import { tauriAdditionalFoldersIpc } from './additionalFoldersIpc';

const globals = globalThis as { __TAURI_INTERNALS__?: unknown };

describe('tauriAdditionalFoldersIpc', () => {
  afterEach(() => {
    delete globals.__TAURI_INTERNALS__;
  });

  it('is absent outside the desktop webview', () => {
    expect(tauriAdditionalFoldersIpc()).toBeUndefined();
  });

  it('sends the host’s command names with snake_case arguments', async () => {
    const invoke = vi.fn(() => Promise.resolve(null));
    globals.__TAURI_INTERNALS__ = { invoke, transformCallback: () => 1 };
    const ipc = tauriAdditionalFoldersIpc()!;
    await ipc.status('w1');
    await ipc.pick('w1');
    await ipc.add('w1', 'pick-1', 1);
    await ipc.remove('w1', '/src/lib');
    await ipc.list();
    expect(invoke.mock.calls.map((call) => (call as unknown[]).slice(0, 2))).toEqual([
      ['additional_folders_status', { workspace_id: 'w1' }],
      ['additional_folder_pick', { workspace_id: 'w1' }],
      ['additional_folder_add', { workspace_id: 'w1', token: 'pick-1', confirmation_version: 1 }],
      ['additional_folder_remove', { workspace_id: 'w1', path: '/src/lib' }],
      ['additional_folders_list', undefined],
    ]);
  });

  it('rejects with the host’s code', async () => {
    globals.__TAURI_INTERNALS__ = { invoke: () => Promise.reject(Object.assign(new Error('not that one'), { code: 'folder_refused' })), transformCallback: () => 1 };
    await expect(tauriAdditionalFoldersIpc()!.pick('w1')).rejects.toMatchObject({ code: 'folder_refused', message: 'not that one' });
  });
});
