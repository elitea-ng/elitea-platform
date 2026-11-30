/**
 * A folder's additional folders, read from the host
 * (`additional_folders_status`) and read again on any `trust://event`: a
 * change in a folder (its worktrees follow it), the policy, or a settings file
 * changed outside the app. `add` and `remove` write the host's answer straight
 * into the cache, then refresh every folder.
 */
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { createContext, createElement, useContext, useEffect, useMemo, type ReactNode } from 'react';

import { tauriAdditionalFoldersIpc, type AdditionalFolders, type AdditionalFoldersIpc } from '@/shared/desktop/additionalFoldersIpc';

import { ADDITIONAL_FOLDERS_CONFIRMATION_VERSION } from './folderCopy';

const IpcContext = createContext<AdditionalFoldersIpc | undefined>(undefined);

/** Tests and the desktop harness hand in their own client. */
export function AdditionalFoldersIpcProvider({ ipc, children }: { ipc: AdditionalFoldersIpc; children: ReactNode }): React.JSX.Element {
  return createElement(IpcContext.Provider, { value: ipc }, children);
}

/** The client, or `undefined` outside the desktop host. */
function useAdditionalFoldersIpc(): AdditionalFoldersIpc | undefined {
  const provided = useContext(IpcContext);
  return useMemo(() => provided ?? tauriAdditionalFoldersIpc(), [provided]);
}

const ROOT = ['additional-folders'] as const;
const statusKey = (workspaceId: string) => [...ROOT, 'status', workspaceId] as const;
const LIST_KEY = [...ROOT, 'list'] as const;

/** The client, with every read refetched whenever the host sends `trust://event`. */
function useLiveIpc(): AdditionalFoldersIpc | undefined {
  const ipc = useAdditionalFoldersIpc();
  const queryClient = useQueryClient();
  useEffect(() => {
    if (ipc === undefined) return undefined;
    let unlisten: (() => void) | undefined;
    let gone = false;
    void ipc
      .onEvent(() => void queryClient.invalidateQueries({ queryKey: ROOT }))
      .then((stop) => (gone ? stop() : (unlisten = stop)))
      .catch(() => undefined);
    return () => {
      gone = true;
      unlisten?.();
    };
  }, [ipc, queryClient]);
  return ipc;
}

export function useAdditionalFolders(workspaceId: string) {
  const ipc = useLiveIpc();
  const query = useQuery({
    queryKey: statusKey(workspaceId),
    queryFn: () => (ipc as AdditionalFoldersIpc).status(workspaceId),
    enabled: ipc !== undefined && workspaceId !== '',
    retry: false,
  });
  return { status: query.data, error: query.error };
}

/** The row is drawn only where the host can answer: in the desktop app. */
export function useAdditionalFoldersOffered(): boolean {
  return useAdditionalFoldersIpc() !== undefined;
}

/** Every root folder with a grant; `offered` is `false` outside the desktop host. */
export function useAdditionalFoldersList() {
  const ipc = useLiveIpc();
  const query = useQuery({ queryKey: LIST_KEY, queryFn: () => (ipc as AdditionalFoldersIpc).list(), enabled: ipc !== undefined, retry: false });
  return { offered: ipc !== undefined, entries: query.data, error: query.error, pending: query.isPending };
}

/** Pick, add and remove; each answer replaces the folder's cached state. */
export function useAdditionalFolderActions() {
  const ipc = useAdditionalFoldersIpc();
  const queryClient = useQueryClient();
  const settle = (status: AdditionalFolders): void => {
    queryClient.setQueryData(statusKey(status.workspace_id), status);
    void queryClient.invalidateQueries({ queryKey: ROOT });
  };
  const pick = useMutation({ mutationFn: (workspaceId: string) => (ipc as AdditionalFoldersIpc).pick(workspaceId) });
  const add = useMutation({
    mutationFn: ({ workspaceId, token }: { workspaceId: string; token: string }) =>
      (ipc as AdditionalFoldersIpc).add(workspaceId, token, ADDITIONAL_FOLDERS_CONFIRMATION_VERSION),
    onSuccess: settle,
  });
  const remove = useMutation({
    mutationFn: ({ workspaceId, path }: { workspaceId: string; path: string }) => (ipc as AdditionalFoldersIpc).remove(workspaceId, path),
    onSuccess: settle,
  });
  return { pick, add, remove };
}
