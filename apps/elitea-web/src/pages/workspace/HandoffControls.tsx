/**
 * The thread's cloud handoff on the session page: the banner above the
 * composer while the thread is not running here, and the dialogs behind it
 * and behind the composer footer's run-location menu (`ComposerControls`).
 */
import Typography from '@mui/material/Typography';

import { ChangedFilesCard, useWorkspaceIpc } from '@/features/workspace';
import {
  CloudThreadBanner,
  EraseCloudCopyDialog,
  HandoffSettingsDialog,
  RemainingTurnsBanner,
  SendToCloudDialog,
  TakeBackDialog,
} from '@/features/workspace-handoff';
import { t } from '@/shared/i18n';

import { ThreadPullRequestCredential } from './ThreadPullRequestCredential';

import type { ThreadHandoff } from './useThreadHandoff';
import type { ProjectId } from '@elitea/client-core/ids';

/** Above the composer, while the thread is not running here; or while later cloud turns can still be taken back. */
export function HandoffBanner({ handoff, projectId }: { handoff: ThreadHandoff; projectId: ProjectId }): React.JSX.Element | null {
  if (handoff.status === undefined) return null;
  // Renders nothing unless later cloud turns can still be taken back here.
  if (!handoff.offLaptop) return <RemainingTurnsBanner status={handoff.status} onTakeBack={() => handoff.open('takeBackRest')} />;
  // The owner (who sent it from here) chooses what the cloud pushes and opens pull requests through. A folder with no
  // upstream (not a repository: its changes travel in a private shadow copy) can never open a pull request: no picker.
  const owned = handoff.status.sent_from_here && handoff.status.executor === 'cloud' && handoff.uuid !== undefined;
  const pullRequests = !owned ? undefined : handoff.status.has_upstream === false ? (
    <Typography variant="bodySmall" color="text.secondary" data-testid="handoff-no-pull-requests">
      {t('workspace.handoff.noUpstream', 'This folder has no remote repository, so the cloud cannot push or open pull requests; take the thread back to get its changes.')}
    </Typography>
  ) : (
    <ThreadPullRequestCredential projectId={String(projectId)} conversationUuid={handoff.uuid ?? ''} />
  );
  return <CloudThreadBanner status={handoff.status} onTakeBack={() => handoff.open('takeBack')} onErase={() => handoff.open('erase')} pullRequests={pullRequests} />;
}

export function HandoffDialogs({
  handoff,
  workspaceId,
  projectId,
  title,
}: {
  handoff: ThreadHandoff;
  workspaceId: string;
  projectId: ProjectId;
  /** The thread's title, for the host's notice when it is taken back by itself. */
  title?: string | undefined;
}): React.JSX.Element | null {
  const { ipc, uuid, dialog } = handoff;
  const workspaceIpc = useWorkspaceIpc();
  if (ipc === undefined || uuid === undefined || dialog === null) return null;
  switch (dialog) {
    case 'send':
      return (
        <SendToCloudDialog
          open
          ipc={ipc}
          workspaceId={workspaceId}
          conversationUuid={uuid}
          {...(title === undefined ? {} : { title })}
          onClose={handoff.close}
          onSent={() => {
            handoff.moved();
            handoff.close();
          }}
        />
      );
    case 'settings':
      return <HandoffSettingsDialog open ipc={ipc} workspaceId={workspaceId} onClose={handoff.close} />;
    case 'takeBack':
    case 'takeBackRest':
      return (
        <TakeBackDialog
          open
          ipc={ipc}
          conversationUuid={uuid}
          rest={dialog === 'takeBackRest'}
          onClose={handoff.close}
          onSettled={handoff.moved}
          // The diffs of what the take back writes, read-only like a recorded turn's.
          renderFiles={workspaceIpc === undefined ? undefined : (files, key) => <ChangedFilesCard ipc={workspaceIpc} turnId={key} files={files} />}
        />
      );
    case 'erase':
      return (
        <EraseCloudCopyDialog
          open
          ipc={ipc}
          conversationUuid={uuid}
          projectId={projectId}
          onClose={handoff.close}
          onErased={() => {
            handoff.moved();
            handoff.close();
          }}
        />
      );
  }
}
