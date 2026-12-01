/**
 * An in-memory `AdditionalFoldersIpc` for tests and the desktop dev harness:
 * `pick` answers `nextPick` (set it to `null` for a cancelled picker), `add`
 * grants the picked path, `remove` takes it off, and `calls` records every
 * command that changes or asks for something.
 */
import type { AdditionalFolder, AdditionalFolders, AdditionalFoldersIpc, PickedFolder } from './additionalFoldersIpc';

const ADDED_AT = '2026-11-29T10:00:00Z';

export const fakeFolder = (path: string, over: Partial<AdditionalFolder> = {}): AdditionalFolder => ({ path, added_at: ADDED_AT, active: true, inactive_reason: null, ...over });

export const fakeAdditionalFolders = (over: Partial<AdditionalFolders> = {}): AdditionalFolders => ({
  workspace_id: 'w1',
  folders: [],
  inherited_from: null,
  editable: true,
  allowed_by_policy: true,
  cleared_by: null,
  confirmation_version: 1,
  max_folders: 16,
  ...over,
});

export interface FakeAdditionalFoldersIpc extends AdditionalFoldersIpc {
  nextPick: PickedFolder | null;
  calls: { picked: string[]; added: { workspaceId: string; token: string; confirmationVersion: number }[]; removed: { workspaceId: string; path: string }[] };
  /** Replace a folder's state and announce it, as the host does. */
  change(next: AdditionalFolders): void;
}

export function createFakeAdditionalFoldersIpc(initial: readonly AdditionalFolders[] = [], names: Readonly<Record<string, { name: string; path: string }>> = {}): FakeAdditionalFoldersIpc {
  const states = new Map(initial.map((state) => [state.workspace_id, state]));
  const handlers = new Set<() => void>();
  const stateOf = (id: string): AdditionalFolders => states.get(id) ?? fakeAdditionalFolders({ workspace_id: id });
  const keep = (next: AdditionalFolders): Promise<AdditionalFolders> => {
    states.set(next.workspace_id, next);
    return Promise.resolve(next);
  };
  const fake: FakeAdditionalFoldersIpc = {
    nextPick: { token: 'pick-1', path: '/Users/me/code/shared-lib', confirmation_version: 1 },
    calls: { picked: [], added: [], removed: [] },
    status: (id) => Promise.resolve(stateOf(id)),
    pick: (id) => {
      fake.calls.picked.push(id);
      return Promise.resolve(fake.nextPick);
    },
    add: (workspaceId, token, confirmationVersion) => {
      fake.calls.added.push({ workspaceId, token, confirmationVersion });
      const state = stateOf(workspaceId);
      return keep({ ...state, cleared_by: null, folders: [...state.folders, fakeFolder(fake.nextPick?.path ?? '')] });
    },
    remove: (workspaceId, path) => {
      fake.calls.removed.push({ workspaceId, path });
      const state = stateOf(workspaceId);
      return keep({ ...state, folders: state.folders.filter((folder) => folder.path !== path) });
    },
    list: () =>
      Promise.resolve(
        [...states.values()]
          .filter((state) => state.inherited_from === null && state.folders.length > 0)
          .map((state) => ({ workspace_id: state.workspace_id, folders: state.folders, ...(names[state.workspace_id] ?? { name: state.workspace_id, path: state.workspace_id }) })),
      ),
    onEvent: (handler) => {
      handlers.add(handler);
      return Promise.resolve(() => void handlers.delete(handler));
    },
    change: (next) => {
      states.set(next.workspace_id, next);
      for (const handler of handlers) handler();
    },
  };
  return fake;
}
