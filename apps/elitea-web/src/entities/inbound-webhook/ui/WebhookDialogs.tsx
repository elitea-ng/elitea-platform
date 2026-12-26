import type { ReactNode } from 'react';

import type { CreateInboundWebhookRequest, InboundWebhook } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

import type { WebhookActions } from '../api/useWebhookActions';
import type { WebhookTargetKind } from '../model/kinds';
import { MoveDialog, RegenerateDialog, ResumeSuspendedDialog, RevokeDialog, RotateDialog } from './ActionDialogs';
import { ConfirmDialog } from './ConfirmDialog';
import { CreateWebhookDialog } from './CreateWebhookDialog';
import { GrantDialogs, type GrantDialogKind } from './GrantDialogs';
import { SecretDialog } from './SecretDialog';

/** The dialog that is open: at most one. */
export type WebhookDialog =
  | { readonly kind: 'create' }
  | { readonly kind: 'rotate' | 'regenerate' | 'resume' | 'move' | 'revoke'; readonly webhook: InboundWebhook }
  | { readonly kind: 'revoke-legacy' }
  | GrantDialogKind;

function isGrantDialog(dialog: WebhookDialog): dialog is GrantDialogKind {
  return dialog.kind === 'grant' || dialog.kind === 'renew-grant' || dialog.kind === 'withdraw-grant' || dialog.kind === 'withdraw-all' || dialog.kind === 'switch';
}

export interface WebhookDialogsProps {
  readonly dialog: WebhookDialog | undefined;
  /** The webhook whose secret is on show, with the secret. */
  readonly secret: InboundWebhook | undefined;
  readonly projectId: string;
  readonly targetKind: WebhookTargetKind;
  readonly actions: WebhookActions;
  readonly onClose: () => void;
  /** Called only when a call went through, with what it answered (undefined for the old trigger): it shows the secret when the answer has one. */
  readonly onDone: (result: InboundWebhook | undefined) => void;
  readonly onSecretClose: () => void;
}

/**
 * Every dialog of the Webhooks section, one at a time. A dialog stays open
 * when its call is refused and shows the reason inside; it closes when the
 * call went through, and the secret, if the answer had one, takes its place.
 */
export function WebhookDialogs(props: WebhookDialogsProps): ReactNode {
  const { dialog, secret, projectId, targetKind, actions, onClose, onDone, onSecretClose } = props;
  if (secret !== undefined) return <SecretDialog webhook={secret} onClose={onSecretClose} />;
  if (dialog === undefined) return null;
  if (isGrantDialog(dialog)) return <GrantDialogs dialog={dialog} project={projectId} actions={actions} onClose={onClose} onDone={onDone} />;
  const common = { busy: actions.busy, error: actions.error, onClose };
  const finish = async (call: Promise<InboundWebhook | undefined>): Promise<void> => {
    const result = await call;
    if (result !== undefined) onDone(result);
  };
  switch (dialog.kind) {
    case 'create':
      return <CreateWebhookDialog kind={targetKind} {...common} onCreate={(body: CreateInboundWebhookRequest) => void finish(actions.create(body))} />;
    case 'rotate':
      return <RotateDialog webhook={dialog.webhook} {...common} onRotate={(hours, token) => void finish(actions.rotate(dialog.webhook, hours, token))} />;
    case 'regenerate':
      return <RegenerateDialog webhook={dialog.webhook} {...common} onConfirm={(token) => void finish(actions.regenerate(dialog.webhook, token))} />;
    case 'resume':
      return <ResumeSuspendedDialog webhook={dialog.webhook} {...common} onConfirm={(token) => void finish(actions.resume(dialog.webhook, token))} />;
    case 'move':
      return <MoveDialog webhook={dialog.webhook} projectId={projectId} {...common} onMove={(version) => void finish(actions.move(dialog.webhook, version))} />;
    case 'revoke':
      return <RevokeDialog webhook={dialog.webhook} {...common} onConfirm={() => void finish(actions.revoke(dialog.webhook))} />;
    case 'revoke-legacy':
      return (
        <ConfirmDialog
          testId="inbound-webhook-legacy-revoke-dialog"
          title={t('entities.inboundWebhook.legacy.revokeTitle', 'Revoke old trigger')}
          body={t(
            'entities.inboundWebhook.legacy.revokeBody',
            'The old trigger stops working at once. A sender that still calls it is refused. This cannot be undone. Make sure a webhook has taken its place.',
          )}
          confirmText={t('entities.inboundWebhook.legacy.revokeConfirm', 'Revoke')}
          alarm
          {...common}
          onConfirm={() =>
            void actions.revokeLegacy().then((done) => {
              if (done) onDone(undefined);
            })
          }
        />
      );
  }
}
