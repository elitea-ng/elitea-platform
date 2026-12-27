import type { ReactNode } from 'react';

import type { InboundWebhook } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

import type { WebhookActions } from '../api/useWebhookActions';
import { ConfirmDialog } from './ConfirmDialog';
import { GrantDialog } from './GrantDialog';
import { RenewDialog } from './RenewDialog';

/** The dialogs of "run without asking": the choice, its renewal, and the three that end or switch it. Each asks before it acts. */
export type GrantDialogKind =
  | { readonly kind: 'grant'; readonly webhook: InboundWebhook }
  | { readonly kind: 'renew-grant'; readonly webhook: InboundWebhook }
  | { readonly kind: 'withdraw-grant'; readonly webhook: InboundWebhook }
  | { readonly kind: 'withdraw-all' }
  | { readonly kind: 'switch'; readonly enable: boolean };

export interface GrantDialogsProps {
  readonly dialog: GrantDialogKind;
  readonly project: string;
  readonly actions: WebhookActions;
  readonly onClose: () => void;
  /** Called when the call went through; the answer carries the new secret after a grant. */
  readonly onDone: (result: InboundWebhook | undefined) => void;
}

export function GrantDialogs({ dialog, project, actions, onClose, onDone }: GrantDialogsProps): ReactNode {
  const common = { busy: actions.busy, error: actions.error, onClose };
  switch (dialog.kind) {
    case 'grant':
      return (
        <GrantDialog
          project={project}
          webhook={dialog.webhook}
          {...common}
          onGrant={(body) =>
            void actions.grant(dialog.webhook, body).then((result) => {
              if (result !== undefined) onDone(result);
            })
          }
        />
      );
    case 'renew-grant':
      return (
        <RenewDialog
          project={project}
          webhook={dialog.webhook}
          {...common}
          onRenew={(expiresAt) =>
            void actions.renewGrant(dialog.webhook, expiresAt).then((done) => {
              if (done) onDone(undefined);
            })
          }
        />
      );
    case 'withdraw-grant':
      return (
        <ConfirmDialog
          testId="inbound-webhook-withdraw-grant-dialog"
          title={t('entities.inboundWebhook.withdraw.title', 'Withdraw run without asking')}
          body={t(
            'entities.inboundWebhook.withdraw.body',
            '{{name}} will ask again at the steps it was allowed to run. Runs that started under the choice are stopped. The secret does not change.',
            { name: dialog.webhook.name },
          )}
          confirmText={t('entities.inboundWebhook.withdraw.confirm', 'Withdraw')}
          alarm
          {...common}
          onConfirm={() =>
            void actions.withdrawGrant(dialog.webhook).then((done) => {
              if (done) onDone(undefined);
            })
          }
        />
      );
    case 'withdraw-all':
      return (
        <ConfirmDialog
          testId="inbound-webhook-withdraw-all-dialog"
          title={t('entities.inboundWebhook.withdrawAll.title', 'Withdraw all')}
          body={t(
            'entities.inboundWebhook.withdrawAll.body',
            'Every webhook of this project will ask again at the steps it was allowed to run, whoever owns it. Runs that started under a choice are stopped. Each owner has to make their choice again.',
          )}
          confirmText={t('entities.inboundWebhook.withdrawAll.confirm', 'Withdraw all')}
          alarm
          {...common}
          onConfirm={() =>
            void actions.withdrawAll().then((count) => {
              if (count !== undefined) onDone(undefined);
            })
          }
        />
      );
    case 'switch':
      return (
        <ConfirmDialog
          testId="inbound-webhook-switch-dialog"
          title={
            dialog.enable
              ? t('entities.inboundWebhook.switch.onTitle', 'Allow run without asking in this project')
              : t('entities.inboundWebhook.switch.offTitle', 'Turn off run without asking')
          }
          body={
            dialog.enable
              ? t('entities.inboundWebhook.switch.onBody', 'Owners of agent webhooks in this project will be able to name tools that run without asking.')
              : t(
                  'entities.inboundWebhook.switch.offBody',
                  'Every choice in this project ends at once, and no owner can make a new one. Each webhook asks again at those steps.',
                )
          }
          confirmText={dialog.enable ? t('entities.inboundWebhook.switch.onConfirm', 'Allow') : t('entities.inboundWebhook.switch.offConfirm', 'Turn off')}
          alarm={!dialog.enable}
          {...common}
          onConfirm={() =>
            void actions.setProjectSwitch(dialog.enable).then((done) => {
              if (done) onDone(undefined);
            })
          }
        />
      );
  }
}
