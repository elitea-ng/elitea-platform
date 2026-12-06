/**
 * One blocked notice (ADR-0058 decision 10, story E6.3): the one way the web
 * shows a refusal of any kind, under an answer or at a refused tool call.
 *
 * It shows the kind's headline, the control's name when the tenant allows
 * it, the wait of a throttle, whether refusals are reported, and the
 * support reference with a copy button. It never shows a detector, a label
 * or a score: the notice does not carry them, and the texts of client-core
 * do not name them. Every field is untrusted (the policy is an
 * administrator-written name, the reference is copied by the person), so
 * every line renders as plain text.
 *
 * Severity: info for a throttle that says when to try again, error for
 * every other refusal.
 */
import type { MouseEvent, ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Typography from '@mui/material/Typography';

import { blockedNoticeText, type BlockedNotice as Notice } from '@elitea/client-core/stream';

import { t } from '@/shared/i18n';
import { handleCopy } from '@/shared/lib/clipboard';

import { blockedNoticeLine } from './blockedNoticeLine';

export interface BlockedNoticeProps {
  /** The notice; nothing renders without one. */
  readonly notice: Notice | undefined;
}

/** @public The severity of a notice: info for a throttle with a wait, error for a refusal. */
export function blockedNoticeSeverity(notice: Notice): 'error' | 'info' {
  return notice.kind === 'rate_limited' && notice.retryAfter !== undefined ? 'info' : 'error';
}

function copyReference(event: MouseEvent, reference: string): void {
  // The notice can sit inside a clickable row (a tool call): copying must not open it.
  event.stopPropagation();
  void handleCopy(reference);
}

export function BlockedNotice({ notice }: BlockedNoticeProps): ReactNode {
  if (notice === undefined) return null;
  const lines = blockedNoticeText(notice);
  const reference = notice.reference;
  return (
    <Alert severity={blockedNoticeSeverity(notice)} variant="outlined" data-testid="blocked-notice" data-kind={notice.kind}>
      {lines.map((line) => (
        <Typography
          key={line.key}
          variant="bodyMedium"
          component="p"
          data-testid={line.key === 'blockedNotice.reference' ? 'blocked-notice-reference' : undefined}
          sx={{ overflowWrap: 'anywhere' }}
        >
          {blockedNoticeLine(line)}
        </Typography>
      ))}
      {reference === undefined ? null : (
        <Box sx={{ mt: 0.5 }}>
          <Button size="small" data-testid="blocked-notice-copy" onClick={(event) => { copyReference(event, reference); }}>
            {t('blockedNotice.copyReference', 'Copy reference')}
          </Button>
        </Box>
      )}
    </Alert>
  );
}
