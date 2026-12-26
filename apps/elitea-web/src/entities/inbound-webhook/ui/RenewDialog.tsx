import type { ReactNode } from 'react';
import { useState } from 'react';

import Typography from '@mui/material/Typography';

import type { InboundWebhook } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { InputBase } from '@/shared/ui/InputBase';

import { useGrantCandidates } from '../api/useProjectViews';
import { grantEnd } from '../model/useGrantForm';
import { ConfirmDialog } from './ConfirmDialog';

export interface RenewDialogProps {
  readonly project: string;
  readonly webhook: InboundWebhook;
  readonly busy: boolean;
  readonly error: unknown;
  /** Called with the new end, as a date and time. */
  readonly onRenew: (expiresAt: string) => void;
  readonly onClose: () => void;
}

/**
 * Renew "run without asking" (ADR-0069 decision 14): move the end of the
 * choice. It asks first. The tools, the limits and the secret stay as they
 * are, and nothing is widened; the server checks again that everything the
 * choice was made for still holds, and says what changed when it does not.
 * The days are limited to what the platform allows, which the server states.
 */
export function RenewDialog({ project, webhook, busy, error, onRenew, onClose }: RenewDialogProps): ReactNode {
  const { candidates, isLoading } = useGrantCandidates(project, webhook.id);
  const limits = candidates?.limits;
  const [typed, setTyped] = useState<string | undefined>(undefined);
  const text = typed ?? (limits === undefined ? '' : String(limits.default_days));
  const days = Number(text);
  const valid = limits !== undefined && Number.isInteger(days) && days >= 1 && days <= limits.max_days;
  return (
    <ConfirmDialog
      testId="inbound-webhook-renew-dialog"
      title={t('entities.inboundWebhook.renew.title', 'Renew run without asking: {{name}}', { name: webhook.name })}
      body={t(
        'entities.inboundWebhook.renew.body',
        'This moves the end of the choice. The tools and the limits stay as they are, and the secret does not change. If anything the choice was made for has changed, it ends and you make a new one.',
      )}
      confirmText={t('entities.inboundWebhook.renew.confirm', 'Renew')}
      confirmDisabled={!valid}
      busy={busy}
      error={error}
      onClose={onClose}
      onConfirm={() => valid && onRenew(grantEnd(days, limits.max_days))}
    >
      {isLoading && <Typography variant="bodySmall">{t('entities.inboundWebhook.grant.loading', 'Reading the tools of this version…')}</Typography>}
      {limits !== undefined && (
        <InputBase
          label={t('entities.inboundWebhook.grant.days', 'Days it lasts (up to {{max}})', { max: limits.max_days })}
          type="number"
          value={text}
          onChange={(event) => setTyped(event.target.value)}
          error={!valid}
          slotProps={{ htmlInput: { 'data-testid': 'inbound-webhook-renew-days', min: 1, max: limits.max_days } }}
        />
      )}
    </ConfirmDialog>
  );
}
