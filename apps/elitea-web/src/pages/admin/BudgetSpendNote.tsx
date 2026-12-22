/**
 * What the period's spend means for the limit in the budget dialog, before it
 * is saved (issue 4159). It never blocks Save: a limit below the spend is a
 * legitimate way to stop a project.
 *
 * The spend is the same figure the budgets table shows, for the same period.
 *
 * ONLY AN ENFORCED LIMIT BLOCKS. With "Enforce this budget" off, or on a
 * gateway that reports it cannot enforce budgets, the note says the limit
 * blocks nothing. The gateway refuses a call when the spend has REACHED the
 * limit, so an equal limit blocks too, and a limit of 0 blocks whatever the
 * spend is.
 */
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { formatSmallUsd } from '@/shared/lib/money';

import { useBudgetEnforcementOff } from './api/adminBudgetsApi';

export interface BudgetSpendNoteProps {
  /**
   * The stored budget the dialog opened on; `undefined` until it is read.
   * `spend` is `undefined` when none is recorded, which is not zero.
   */
  readonly stored: { readonly spend?: number | undefined } | undefined;
  /** The limit as typed; `undefined` for no limit or for text that is not a limit. */
  readonly limit: number | undefined;
  /** The dialog's "Enforce this budget" switch. */
  readonly enabled: boolean;
}

function blockedText(limit: number, spend: number | undefined): string {
  if (limit === 0) {
    return t(
      'pages.admin.budgets.spendNote.zeroLimit',
      'A limit of 0 blocks shared-model calls immediately, whatever is spent.',
    );
  }
  const amount = formatSmallUsd(spend ?? 0);
  return limit === spend
    ? t(
        'pages.admin.budgets.spendNote.atLimit',
        'This limit equals the {{spend}} already spent, so shared-model calls will be blocked immediately.',
        { spend: amount },
      )
    : t(
        'pages.admin.budgets.spendNote.blocked',
        'This limit is below the {{spend}} already spent, so shared-model calls will be blocked immediately.',
        { spend: amount },
      );
}

/** Mounted only for a limit the spend has reached, so the gateway status is read only then. */
function ReachedLimit(props: {
  readonly limit: number;
  readonly spend: number | undefined;
  readonly enabled: boolean;
}): ReactNode {
  const { limit, spend, enabled } = props;
  const enforcementOff = useBudgetEnforcementOff();
  if (enabled && !enforcementOff) {
    return (
      <Alert severity="warning" data-testid="admin-budget-below-spend">
        {blockedText(limit, spend)}
      </Alert>
    );
  }
  return (
    <Alert severity="info" data-testid="admin-budget-below-spend-unenforced">
      {t(
        'pages.admin.budgets.spendNote.notEnforced',
        'Shared-model calls would be blocked immediately at this limit, but it is not enforced, so it blocks no calls.',
      )}
    </Alert>
  );
}

export function BudgetSpendNote({ stored, limit, enabled }: BudgetSpendNoteProps): ReactNode {
  if (stored === undefined) return null;
  const { spend } = stored;
  const reached = limit !== undefined && (limit === 0 || (spend !== undefined && limit <= spend));
  return (
    <>
      <Typography variant="bodySmall" sx={{ color: 'role.text', my: 1 }} data-testid="admin-budget-spend">
        {spend === undefined
          ? t('pages.admin.budgets.spendNote.unknown', 'Spent this month: Unknown. No spend is recorded for this month.')
          : t('pages.admin.budgets.spendNote.spent', 'Spent this month: {{spend}}', { spend: formatSmallUsd(spend) })}
      </Typography>
      {reached && <ReachedLimit limit={limit} spend={spend} enabled={enabled} />}
    </>
  );
}
