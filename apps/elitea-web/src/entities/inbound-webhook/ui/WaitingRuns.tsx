import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import { Link } from '@tanstack/react-router';

import type { InboundWebhookWaitingRun } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { chatRoute } from '@/shared/lib/chatAddress';

import { whenText } from '../model/address';

export interface WaitingRunsProps {
  readonly project: string;
  readonly runs: readonly InboundWebhookWaitingRun[];
}

/**
 * "Action needed": runs of webhooks that wait for an answer. Only the member
 * who owns the run's conversation can answer it, so only that member gets
 * the link; anyone else who sees the run (an administrator) is told whose it
 * is, and is not offered a button that the server would refuse.
 */
export function WaitingRuns({ project, runs }: WaitingRunsProps): ReactNode {
  if (runs.length === 0) return null;
  return (
    <Box
      component="section"
      aria-label={t('entities.inboundWebhook.waiting.title', 'Action needed')}
      data-testid="inbound-webhook-waiting"
      sx={{ display: 'flex', flexDirection: 'column', gap: 1, padding: 2, borderRadius: (theme) => theme.vars.shape.radiusSm, border: 1, borderColor: 'role.warning' }}
    >
      <Typography variant="labelMedium">{t('entities.inboundWebhook.waiting.title', 'Action needed')}</Typography>
      <Box component="ul" sx={{ margin: 0, padding: 0, listStyle: 'none', display: 'flex', flexDirection: 'column', gap: 1 }}>
        {runs.map((run) => (
          <Box component="li" key={run.conversation_id} sx={{ display: 'flex', gap: 2, alignItems: 'baseline', flexWrap: 'wrap' }} data-testid={`inbound-webhook-waiting-${run.conversation_id}`}>
            <Typography variant="bodyMedium">
              {t('entities.inboundWebhook.waiting.line', 'A run of {{name}} has waited since {{when}}.', { name: run.webhook_name, when: whenText(run.waiting_since, '') })}
            </Typography>
            {run.can_answer ? (
              <Link {...chatRoute(project, run.conversation_id)} data-testid={`inbound-webhook-waiting-open-${run.conversation_id}`}>
                {t('entities.inboundWebhook.waiting.open', 'Answer in the chat')}
              </Link>
            ) : (
              <Typography variant="bodySmall" color="role.textMuted" data-testid={`inbound-webhook-waiting-owner-only-${run.conversation_id}`}>
                {t('entities.inboundWebhook.waiting.ownerOnly', 'Only the owner of the webhook can answer.')}
              </Typography>
            )}
          </Box>
        ))}
      </Box>
    </Box>
  );
}
