import type { ReactNode } from 'react';
import { useCallback, useState } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import type { InboundWebhook } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import type { VersionId } from '@elitea/client-core/ids';

import { useVersionWebhooks, toWebhookScope } from '../api/useVersionWebhooks';
import { useWebhookActions } from '../api/useWebhookActions';
import type { WebhookTargetKind } from '../model/kinds';
import { LegacyTrigger } from './LegacyTrigger';
import { WebhookDialogs, type WebhookDialog } from './WebhookDialogs';
import { WebhookError } from './WebhookError';
import { WebhookTable, type WebhookRowAction } from './WebhookTable';

export interface WebhooksProps {
  readonly projectId: string | undefined;
  readonly versionId: VersionId | undefined;
  /** What the version is: an agent or a pipeline. A webhook is made for that kind. */
  readonly kind: WebhookTargetKind;
  /** The person may read but not change. */
  readonly isReadOnly: boolean;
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
 */
export function Webhooks({ projectId, versionId, kind, isReadOnly }: WebhooksProps): ReactNode {
  const scope = toWebhookScope(projectId, versionId);
  const { webhooks, legacy, truncated, isLoading, isError } = useVersionWebhooks(scope);
  const actions = useWebhookActions(scope);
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
      // A secret is on the answer of create, rotate, regenerate and the resume of a suspended webhook.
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

  if (scope === undefined) return null;

  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 2 }} data-testid="inbound-webhooks">
      <Typography variant="bodyMedium" color="role.textMuted">
        {t(
          'entities.inboundWebhook.intro',
          'A sender starts this version by calling the address of a webhook with its secret. A run uses the access of the owner of the webhook, who is the member who made it.',
        )}
      </Typography>
      <Box>
        <BaseBtn variant="contained" size="small" disabled={isReadOnly || actions.busy} onClick={() => setDialog({ kind: 'create' })} data-testid="inbound-webhook-create">
          {t('entities.inboundWebhook.create.open', 'Create webhook')}
        </BaseBtn>
      </Box>
      {dialog === undefined && <WebhookError error={actions.error} />}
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
      <WebhookTable webhooks={isLoading ? [] : webhooks} isReadOnly={isReadOnly} busy={actions.busy} onAction={onAction} />
      {legacy !== undefined && (
        <LegacyTrigger trigger={legacy} isReadOnly={isReadOnly} busy={actions.busy} onRevoke={() => setDialog({ kind: 'revoke-legacy' })} />
      )}
      <WebhookDialogs
        dialog={dialog}
        secret={secret}
        projectId={scope.project}
        targetKind={kind}
        actions={actions}
        onClose={closeDialog}
        onDone={done}
        onSecretClose={() => setSecret(undefined)}
      />
    </Box>
  );
}
