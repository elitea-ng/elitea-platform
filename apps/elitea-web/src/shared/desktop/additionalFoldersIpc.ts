/**
 * The typed client for a folder's additional folders (IPC.md, "Additional
 * folders"): directories outside a workspace folder that its agent may read,
 * never write. The HOST opens the native folder picker (`pick`); the webview
 * never sends a path to grant, only the pick's token with the version of the
 * confirmation text the person accepted. A task worktree uses its folder's
 * list. Wire shapes are the host's (snake_case). Failures reject with a
 * `WorkspaceIpcError` whose `code` is `workspace_unknown`,
 * `folders_not_allowed`, `folder_refused`, `too_many_folders`,
 * `pick_expired`, `confirmation_outdated` or `storage`. Changes arrive on
 * `trust://event`.
 */
import type { HostInvoke } from './hostBridge';
import { TRUST_EVENT_CHANNEL } from './trustIpc';
import { tauriListen, toWorkspaceIpcError, type ListenFn, type TauriEventInternals } from './workspaceIpc';

export interface AdditionalFolder {
  path: string;
  added_at: string;
  active: boolean;
  /** Why the agent cannot use it now: the folder is gone, was moved or replaced, or may not be granted any more. */
  inactive_reason: null | 'missing' | 'moved' | 'refused';
}

export interface AdditionalFolders {
  workspace_id: string;
  folders: AdditionalFolder[];
  /** A task worktree: the root folder whose list this is. */
  inherited_from: string | null;
  /** `false` in a task worktree, or when the policy does not allow local work. */
  editable: boolean;
  allowed_by_policy: boolean;
  /** The list was cleared because a settings file changed outside the app. */
  cleared_by: null | 'tamper';
  /** The confirmation text version the host accepts. */
  confirmation_version: number;
  max_folders: number;
}

/** What the person chose in the host's folder picker; `token` grants it once, within a short time. */
export interface PickedFolder {
  token: string;
  path: string;
  confirmation_version: number;
}

/** A root folder with at least one grant (`additional_folders_list`). */
interface AdditionalFoldersEntry {
  workspace_id: string;
  name: string;
  path: string;
  folders: AdditionalFolder[];
}

export interface AdditionalFoldersIpc {
  status(workspaceId: string): Promise<AdditionalFolders>;
  /** Opens the native folder picker; `null`: the person cancelled it. */
  pick(workspaceId: string): Promise<PickedFolder | null>;
  add(workspaceId: string, token: string, confirmationVersion: number): Promise<AdditionalFolders>;
  remove(workspaceId: string, path: string): Promise<AdditionalFolders>;
  list(): Promise<AdditionalFoldersEntry[]>;
  /** Subscribe to `trust://event`; any event means "read again". Resolves once live, with its unsubscribe. */
  onEvent(handler: () => void): Promise<() => void>;
}

function createAdditionalFoldersIpc(hostInvoke: HostInvoke, listen: ListenFn): AdditionalFoldersIpc {
  const invoke = <T>(command: string, args?: Record<string, unknown>): Promise<T> =>
    hostInvoke<T>(command, args).catch((error: unknown) => {
      throw toWorkspaceIpcError(error);
    });
  return {
    status: (workspaceId) => invoke<AdditionalFolders>('additional_folders_status', { workspace_id: workspaceId }),
    pick: (workspaceId) => invoke<PickedFolder | null>('additional_folder_pick', { workspace_id: workspaceId }),
    add: (workspaceId, token, confirmationVersion) =>
      invoke<AdditionalFolders>('additional_folder_add', { workspace_id: workspaceId, token, confirmation_version: confirmationVersion }),
    remove: (workspaceId, path) => invoke<AdditionalFolders>('additional_folder_remove', { workspace_id: workspaceId, path }),
    list: () => invoke<AdditionalFoldersEntry[]>('additional_folders_list'),
    onEvent: (handler) => listen(TRUST_EVENT_CHANNEL, () => handler()),
  };
}

/** The real client, or `undefined` outside the Tauri webview. */
export function tauriAdditionalFoldersIpc(): AdditionalFoldersIpc | undefined {
  const internals = (globalThis as { __TAURI_INTERNALS__?: Partial<TauriEventInternals> }).__TAURI_INTERNALS__;
  if (internals?.invoke === undefined || internals.transformCallback === undefined) return undefined;
  const bound: TauriEventInternals = {
    invoke: internals.invoke.bind(internals),
    transformCallback: internals.transformCallback.bind(internals),
  };
  return createAdditionalFoldersIpc(bound.invoke, tauriListen(bound));
}
