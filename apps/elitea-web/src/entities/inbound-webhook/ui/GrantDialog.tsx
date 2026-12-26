import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import type { CreateInboundWebhookGrantRequest, InboundWebhook, InboundWebhookGrantCandidates } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal';

import { useGrantCandidates } from '../api/useProjectViews';
import { answerMayBeLost } from '../model/errors';
import { blockedText } from '../model/grantText';
import { useGrantForm, type GrantForm } from '../model/useGrantForm';
import { GrantConfirmations, GrantLimitFields } from './GrantFields';
import { GrantToolList } from './GrantToolList';
import { WebhookError } from './WebhookError';

export interface GrantDialogProps {
  readonly project: string;
  readonly webhook: InboundWebhook;
  readonly busy: boolean;
  readonly error: unknown;
  readonly onGrant: (body: CreateInboundWebhookGrantRequest) => void;
  readonly onClose: () => void;
}

function Choice({ candidates, form }: { readonly candidates: InboundWebhookGrantCandidates; readonly form: GrantForm }): ReactNode {
  return (
    <>
      <Typography variant="bodyMedium">
        {t(
          'entities.inboundWebhook.grant.intro',
          'A run that starts from this webhook stops at a step that needs approval, because nobody is there. Name the tools that may run at that step without asking. Every other step still asks.',
        )}
      </Typography>
      <GrantToolList candidates={candidates} selected={form.selected} onToggle={form.toggle} />
      {candidates.not_listed.length > 0 && (
        <Typography variant="bodySmall" color="role.textMuted">
          {t('entities.inboundWebhook.grant.notListed', 'The tools of these toolkits are not known here, so none can be named: {{names}}', { names: candidates.not_listed.join(', ') })}
        </Typography>
      )}
      <GrantLimitFields form={form} limits={candidates.limits} />
      <GrantConfirmations form={form} />
    </>
  );
}

/**
 * "Run without asking" for one webhook (ADR-0069 decision 14). The owner names
 * the tools that may run with no one to approve them, for how long, and
 * within what limits. Nothing is chosen for them: no tool is ticked, and the
 * warning is a box the owner ticks. The browser never decides which tool may
 * be named: the server judged each one, and judges again on the call.
 */
export function GrantDialog({ project, webhook, busy, error, onGrant, onClose }: GrantDialogProps): ReactNode {
  const { candidates, isLoading, error: loadError } = useGrantCandidates(project, webhook.id);
  const form = useGrantForm(candidates);
  const request = form.request();
  return (
    <BaseModal
      open
      variant="simple"
      title={t('entities.inboundWebhook.grant.title', 'Run without asking: {{name}}', { name: webhook.name })}
      onClose={onClose}
      onConfirm={() => request !== undefined && onGrant(request)}
      actions={{ confirmText: t('entities.inboundWebhook.grant.confirm', 'Allow without asking'), confirmDisabled: request === undefined, confirming: busy }}
      data-testid="inbound-webhook-grant-dialog"
      content={
        <Box sx={{ display: 'flex', flexDirection: 'column', gap: 2, padding: 2 }}>
          {isLoading && <Typography variant="bodyMedium">{t('entities.inboundWebhook.grant.loading', 'Reading the tools of this version…')}</Typography>}
          <WebhookError error={loadError ?? undefined} />
          {candidates?.blocked_by !== undefined && (
            <Typography variant="bodyMedium" color="role.danger" role="alert" data-testid="inbound-webhook-grant-blocked">
              {blockedText(candidates.blocked_by)}
            </Typography>
          )}
          {candidates?.can_grant === true && <Choice candidates={candidates} form={form} />}
          {answerMayBeLost(error) ? (
            <Typography variant="bodySmall" color="role.danger" role="alert" data-testid="inbound-webhook-grant-lost">
              {t(
                'entities.inboundWebhook.grant.answerLost',
                'No answer came. The choice may have been made, and then the webhook has a new secret that you have not seen. Close this window and look at the row. If it runs without asking, withdraw it and make it again to get a new secret, or choose Rotate secret, which ends the choice.',
              )}
            </Typography>
          ) : (
            <WebhookError error={error} />
          )}
        </Box>
      }
    />
  );
}
