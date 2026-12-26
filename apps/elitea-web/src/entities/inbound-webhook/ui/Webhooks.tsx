import type { ReactNode } from 'react';
import { useCallback, useState } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import type { InboundWebhook } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import type { VersionId } from '@elitea/client-core/ids';

import { useCanManageWebhooks, useOwnerNames } from '../api/useManagerView';
import { useGrantSettings, useLegacyTriggers, useWaitingRuns } from '../api/useProjectViews';
import { useVersionWebhooks, toWebhookScope } from '../api/useVersionWebhooks';
import { useWebhookActions, type WebhookActions } from '../api/useWebhookActions';
import type { WebhookTargetKind } from '../model/kinds';
import { LegacyTrigger } from './LegacyTrigger';
import { LegacyTriggerList } from './LegacyTriggerList';
import { ProjectTools } from './ProjectTools';
import { WaitingRuns } from './WaitingRuns';
import { WebhookDialogs, type WebhookDialog } from './WebhookDialogs';
import { WebhookError } from './WebhookError';
import { WebhookTable, type WebhookRowAction } from './WebhookTable';

export interface WebhooksProps {
  readonly projectId: string | undefined;
  /** The version of the editor. It may be unknown for a moment: the section then draws nothing. */
  readonly versionId?: VersionId | undefined;
  /** The Settings page: every webhook of the project, not those of one version. */
  readonly wholeProject?: boolean;
  /** What the version is: an agent or a pipeline. A webhook is made for that kind. Absent for the whole project, where none is made. */
  readonly kind?: WebhookTargetKind;
  /** The person may read but not change. */
  readonly isReadOnly: boolean;
}

function useWebhookDialogState(actions: WebhookActions) {
  const [dialog, setDialog] = useState<WebhookDialog | undefined>(undefined);
  const [secret, setSecret] = useState<InboundWebhook | undefined>(undefined);
  const { clearError } = actions;

  const closeDialog = useCallback(() => {
    clearError();
    setDialog(undefined);
  }, [clearError]);

  const done = useCallback(
    (result: InboundWebhook | undefined) => {
      closeDialog();
      // A secret is on the answer of create, rotate, regenerate, grant and the resume of a suspended webhook.
      if (result?.secret !== undefined) setSecret(result);
    },
    [closeDialog],
  );

  const onAction = useCallback(
    (action: WebhookRowAction, webhook: InboundWebhook) => {
      // A paused webhook resumes with its own secret; only a suspended one needs the question.
      if (action === 'resume' && webhook.state === 'paused') {
        void actions.resume(webhook);
        return;
      }
      if (action === 'pause') {
        void actions.pause(webhook);
        return;
      }
      setDialog({ kind: action, webhook });
    },
    [actions],
  );
  return { dialog, setDialog, secret, setSecret, closeDialog, done, onAction };
}

function Notices({ error, isError, truncated }: { readonly error: unknown; readonly isError: boolean; readonly truncated: boolean }): ReactNode {
  return (
    <>
      <WebhookError error={error} />
      {isError && (
        <Typography variant="bodySmall" color="role.danger" role="alert" data-testid="inbound-webhooks-load-error">
          {t('entities.inboundWebhook.loadError', 'The webhooks could not be loaded. Reload the page and try again.')}
        </Typography>
      )}
      {truncated && (
        <Typography variant="bodySmall" color="role.warning" data-testid="inbound-webhooks-truncated">
          {t('entities.inboundWebhook.truncated', 'Only the newest 500 webhooks are shown. Revoke or move the ones you no longer use.')}
        </Typography>
      )}
    </>
  );
}

interface ManagerFilter {
  readonly canManage: boolean;
  readonly ownerId: string;
  readonly setOwnerId: (id: string) => void;
  /** The `owner_id` the list is asked with: only a manager's choice counts. */
  readonly filter: string | undefined;
  readonly choices: ReturnType<typeof useOwnerNames>['choices'];
  /** The names for the owner column; set only when the page lists the whole project for a manager. */
  readonly names: ReadonlyMap<string, string> | undefined;
}

/** The owner column and filter: the server's permission decides who has them. */
function useManagerFilter(project: string | undefined, wholeProject: boolean): ManagerFilter {
  const canManage = useCanManageWebhooks(project);
  const [ownerId, setOwnerId] = useState('');
  const owners = useOwnerNames(project, wholeProject && canManage);
  return {
    canManage,
    ownerId,
    setOwnerId,
    filter: canManage && ownerId !== '' ? ownerId : undefined,
    choices: owners.choices,
    names: wholeProject && canManage ? owners.names : undefined,
  };
}

function CreateButton({ disabled, onClick }: { readonly disabled: boolean; readonly onClick: () => void }): ReactNode {
  return (
    <Box>
      <BaseBtn variant="contained" size="small" disabled={disabled} onClick={onClick} data-testid="inbound-webhook-create">
        {t('entities.inboundWebhook.create.open', 'Create webhook')}
      </BaseBtn>
    </Box>
  );
}

/** What only the page of the whole project has: the runs that wait and, for a manager, the tools. */
function ProjectHead({ project, manager, busy, onDialog }: { readonly project: string; readonly manager: ManagerFilter; readonly busy: boolean; readonly onDialog: (dialog: WebhookDialog) => void }): ReactNode {
  const settings = useGrantSettings(project, manager.canManage);
  const waiting = useWaitingRuns(project);
  return (
    <>
      <WaitingRuns project={project} runs={waiting} />
      {manager.canManage && (
        <ProjectTools
          settings={settings}
          owners={manager.choices}
          ownerId={manager.ownerId}
          busy={busy}
          onOwner={manager.setOwnerId}
          onSwitch={(enable) => onDialog({ kind: 'switch', enable })}
          onWithdrawAll={() => onDialog({ kind: 'withdraw-all' })}
        />
      )}
    </>
  );
}

function ProjectTail({ project }: { readonly project: string }): ReactNode {
  const oldTriggers = useLegacyTriggers(project);
  return <LegacyTriggerList triggers={oldTriggers.items} truncated={oldTriggers.truncated} />;
}

/**
 * The inbound webhooks of one agent or pipeline version (ADR-0069), the one
 * component the agent editor and the pipeline editor both show.
 *
 * It lists the webhooks of the version that the person owns (the server
 * lists only the caller's own); it makes one,
 * shows its address and secret once, and pauses, resumes, rotates,
 * regenerates, moves and revokes it. The old trigger of the version, made
 * before webhooks existed, is shown beneath, read only except revoke.
 * It draws nothing until the project and the version are known.
 *
 * With `wholeProject` it is the Settings page: every webhook of the project (a
 * member's own, or every member's for a person with the manage permission),
 * with what each one runs, who owns it, whether it runs without asking, the
 * runs that wait, and the old triggers that end at the switch.
 */
export function Webhooks({ projectId, versionId, kind, isReadOnly, wholeProject = false }: WebhooksProps): ReactNode {
  const scope = toWebhookScope(projectId, versionId, wholeProject);
  const manager = useManagerFilter(scope?.project, wholeProject);
  const { webhooks, legacy, truncated, isLoading, isError } = useVersionWebhooks(scope, manager.filter);
  const actions = useWebhookActions(scope);
  const { dialog, setDialog, secret, setSecret, closeDialog, done, onAction } = useWebhookDialogState(actions);

  if (scope === undefined) return null;

  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 2 }} data-testid="inbound-webhooks">
      <Typography variant="bodyMedium" color="role.textMuted">
        {t(
          'entities.inboundWebhook.intro',
          'A sender starts this version by calling the address of a webhook with its secret. A run uses the access of the owner of the webhook, who is the member who made it.',
        )}
      </Typography>
      {wholeProject ? (
        <ProjectHead project={scope.project} manager={manager} busy={actions.busy} onDialog={setDialog} />
      ) : (
        <CreateButton disabled={isReadOnly || actions.busy} onClick={() => setDialog({ kind: 'create' })} />
      )}
      <Notices error={dialog === undefined ? actions.error : undefined} isError={isError} truncated={truncated} />
      <WebhookTable
        webhooks={isLoading ? [] : webhooks}
        isReadOnly={isReadOnly}
        busy={actions.busy}
        showTarget={wholeProject}
        owners={manager.names}
        onAction={onAction}
      />
      {wholeProject && <ProjectTail project={scope.project} />}
      <LegacyTrigger trigger={legacy} isReadOnly={isReadOnly} busy={actions.busy} onRevoke={() => setDialog({ kind: 'revoke-legacy' })} />
      <WebhookDialogs
        dialog={dialog}
        secret={secret}
        projectId={scope.project}
        targetKind={kind ?? 'agent'}
        actions={actions}
        onClose={closeDialog}
        onDone={done}
        onSecretClose={() => setSecret(undefined)}
      />
    </Box>
  );
}
