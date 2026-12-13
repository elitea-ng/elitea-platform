/**
 * "Verify integrity" in the Audit Trail header (ADR-0058 E10.7, issue 2479).
 *
 * Rendered only for an operator whose capability document holds
 * `audit_trail_view` (presentation only: the route is gated server-side on
 * `models.admin.audit_trail.view`). Click-only and bounded: see
 * `./useAuditChainVerify`. A walk the bound stopped reads "partially
 * verified", never "verified"; a break names the first chain position that
 * does not verify and the row there. A break an operator re-anchored is
 * named with the positions it skipped (ADR-0058 E4.15b), so a walk that
 * holds after a re-anchor never reads as if every row was checked. No row
 * content is shown.
 */
import type { ReactNode } from 'react';

import VerifiedUserOutlinedIcon from '@mui/icons-material/VerifiedUserOutlined';
import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import CircularProgress from '@mui/material/CircularProgress';

import { t } from '@/shared/i18n';

import { useAdminConsole } from './api/adminConsoleApi';
import { useAuditChainVerify, type AuditChainOutcome } from './useAuditChainVerify';

/** The erased rows, when there are any: their link held, their content cannot be checked. */
function erasedText(outcome: AuditChainOutcome): string {
  if (outcome.kind === 'failed' || outcome.erased === 0) return '';
  return ` ${t(
    'pages.admin.audit.verify.erased',
    '{{count}} rows of deleted users had their email erased: their link holds, their content is not checked.',
    { count: outcome.erased },
  )}`;
}

/** The re-anchored ranges the walks skipped, when there are any. */
function acknowledgedText(outcome: AuditChainOutcome): string {
  if (outcome.kind === 'failed' || outcome.acknowledged.length === 0) return '';
  const ranges = outcome.acknowledged
    .map((a) =>
      a.break_sequence === a.acknowledged_at_sequence
        ? String(a.break_sequence)
        : `${a.break_sequence}–${a.acknowledged_at_sequence}`,
    )
    .join(', ');
  return ` ${t(
    'pages.admin.audit.verify.acknowledged',
    'Re-anchored: positions {{ranges}} were acknowledged by a signed chain link and are not checked.',
    { ranges },
  )}`;
}

function outcomeText(outcome: AuditChainOutcome): string {
  return statusText(outcome) + erasedText(outcome) + acknowledgedText(outcome);
}

function statusText(outcome: AuditChainOutcome): string {
  switch (outcome.kind) {
    case 'verified':
      return t('pages.admin.audit.verify.verified', 'Verified: {{count}} rows hold, through position {{head}}.', {
        count: outcome.checked,
        head: outcome.report.head_seq,
      });
    case 'partial':
      return t(
        'pages.admin.audit.verify.partial',
        'Partially verified: {{count}} rows hold; positions from {{next}} are not checked yet.',
        { count: outcome.checked, next: outcome.report.next_from ?? '' },
      );
    case 'broken':
      return t('pages.admin.audit.verify.broken', 'Chain broken at position {{position}} (row {{row}}, {{reason}}).', {
        position: outcome.report.break?.partition_seq ?? '',
        row: outcome.report.break?.row_id ?? '—',
        reason: outcome.report.break?.reason ?? '',
      });
    case 'failed':
      return t('pages.admin.audit.verify.failed', 'The integrity check could not run.');
  }
}

const SEVERITY = { verified: 'success', partial: 'warning', broken: 'error', failed: 'error' } as const;

export function AuditChainVerify(): ReactNode {
  const holds = useAdminConsole().holdsAction('audit_trail_view') === true;
  const { outcome, pending, onVerify, onContinue } = useAuditChainVerify();
  if (!holds) return null;

  return (
    <Box sx={{ display: 'flex', alignItems: 'center', gap: 1, flexWrap: 'wrap' }}>
      <Button
        variant="elitea"
        color="tertiary"
        size="small"
        startIcon={pending ? <CircularProgress size={14} /> : <VerifiedUserOutlinedIcon fontSize="small" />}
        onClick={onVerify}
        disabled={pending}
        data-testid="admin-audit-verify"
      >
        {t('pages.admin.audit.verify.action', 'Verify integrity')}
      </Button>
      {outcome === null ? null : (
        <Alert severity={SEVERITY[outcome.kind]} data-testid="admin-audit-verify-result" sx={{ py: 0 }}>
          {outcomeText(outcome)}
        </Alert>
      )}
      {outcome?.kind === 'partial' ? (
        <Button size="small" onClick={onContinue} disabled={pending} data-testid="admin-audit-verify-continue">
          {t('pages.admin.audit.verify.continue', 'Continue')}
        </Button>
      ) : null}
    </Box>
  );
}
