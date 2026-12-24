/**
 * Runs a `ShellAction`. The single dispatcher behind the shortcuts, the
 * palette, the sidebar and the host's `app://command`.
 *
 * A folder opened with no project yet joins `projectId`, the project the
 * sidebar is on, so it is listed where it was opened (`LocalWorkSection.tsx`).
 */
import { useCallback } from 'react';

import { useNavigate, useRouter } from '@tanstack/react-router';
import { useQueryClient } from '@tanstack/react-query';

import { describeWorkspaceError, lastLocation, useWorkspaceIpc } from '@/features/workspace';
import type { Workspace } from '@/shared/desktop/workspaceIpc';
import { t } from '@/shared/i18n';

import type { ShellAction } from '../lib/shellActions';
import { useDesktopLayout } from './desktopLayout.store';
import { wireIdOrNone } from '@elitea/client-core/ids';

export const WORKSPACE_LIST_KEY = ['workspace', 'list'] as const;

export function useShellActions(projectId?: string): (action: ShellAction) => void {
  const navigate = useNavigate();
  const router = useRouter();
  const ipc = useWorkspaceIpc();
  const queryClient = useQueryClient();

  const openWorkspace = useCallback(
    (workspaceId: string, conversationId?: string) => {
      void navigate({
        to: '/workspaces/$workspaceId',
        params: { workspaceId },
        search: conversationId === undefined || conversationId === '' ? {} : { conversation: conversationId },
      });
    },
    [navigate],
  );

  const refreshWorkspaces = useCallback(
    (): Promise<void> => queryClient.invalidateQueries({ queryKey: WORKSPACE_LIST_KEY }),
    [queryClient],
  );

  /** A folder with no project joins the sidebar's; one that has a project keeps it. */
  const adopt = useCallback(
    async (workspace: Pick<Workspace, 'id' | 'project_id'> | undefined): Promise<void> => {
      const target = wireIdOrNone(projectId);
      if (workspace === undefined || workspace.project_id !== null || ipc === undefined || target === undefined) return;
      await ipc.bindProject(workspace.id, target).catch(() => undefined);
    },
    [ipc, projectId],
  );

  return useCallback(
    (action: ShellAction) => {
      const layout = useDesktopLayout.getState();
      // Every action but the palette toggle itself leaves the palette.
      if (action.type !== 'command_palette') layout.setPaletteOpen(false);
      const handlers: { [K in ShellAction['type']]: (a: Extract<ShellAction, { type: K }>) => void } = {
        command_palette: () => layout.setPaletteOpen(!layout.paletteOpen),
        toggle_sidebar: () => layout.setSidebarOpen(!layout.sidebarOpen),
        toggle_changes: () => layout.toggleInspector(),
        toggle_plan: () => layout.session?.togglePlanMode(),
        toggle_browser: () => layout.session?.toggleBrowser?.(),
        send_to_cloud: () => layout.session?.sendToCloud?.(),
        open_in_chat: () => layout.session?.openInChat?.(),
        choose_agent: () => layout.session?.chooseAgent?.(),
        create_agent: () => layout.session?.createAgent?.(),
        index_settings: () => layout.session?.indexSettings?.(),
        handoff_settings: () => layout.session?.handoffSettings?.(),
        back: () => router.history.back(),
        forward: () => router.history.forward(),
        settings: () => void navigate({ to: '/settings' }),
        go: (a) => void navigate({ to: a.to }),
        folders: () => {
          const last = lastLocation.read();
          if (last === null) void navigate({ to: '/workspaces' });
          else openWorkspace(last.workspaceId, last.conversationId);
        },
        open_workspace: (a) => openWorkspace(a.workspaceId, a.conversationId),
        new_thread: () => {
          if (layout.session !== null) {
            layout.session.newThread();
            return;
          }
          const last = lastLocation.read();
          if (last !== null) openWorkspace(last.workspaceId);
          else void navigate({ to: '/workspaces' });
        },
        // The in-app button: the host's `workspace_open` runs the picker and answers here.
        open_folder: () => {
          ipc?.open().then(
            async (workspace) => {
              if (workspace === null) return;
              await adopt(workspace);
              await refreshWorkspaces();
              openWorkspace(workspace.id);
            },
            (error: unknown) => layout.setNotice(describeWorkspaceError(error)),
          );
        },
        workspaces_changed: (a) =>
          void refreshWorkspaces()
            .then(() => adopt(queryClient.getQueryData<Workspace[]>(WORKSPACE_LIST_KEY)?.find((workspace) => workspace.id === a.workspaceId)))
            .then(refreshWorkspaces)
            .then(() => openWorkspace(a.workspaceId)),
        notice: (a) => layout.setNotice(a.message === '' ? t('desktop.shell.openFolderFailed', 'That folder could not be opened.') : a.message),
        // A thread on screen takes dropped files as image attachments (the host refuses what is not an image, and says why).
        files_dropped: (a) => {
          const attach = layout.session?.attachFiles;
          if (attach !== undefined && a.paths.length > 0) attach(a.paths);
          else layout.setNotice(t('desktop.shell.dropFolder', 'Drop a folder, not files, to open it as a workspace.'));
        },
      };
      (handlers[action.type] as (a: ShellAction) => void)(action);
    },
    [adopt, ipc, navigate, openWorkspace, queryClient, refreshWorkspaces, router],
  );
}
