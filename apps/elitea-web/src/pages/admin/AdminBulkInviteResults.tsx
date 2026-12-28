/**
 * The per-pair result table of the bulk invite (issue 247).
 *
 * Split out of `./AdminBulkInviteDialog` because the outcome vocabulary is a
 * fact about the SERVER's contract, not about the dialog's form state, and
 * because eight branches in one render put that component past the repo's
 * complexity budget.
 *
 * Every outcome gets its own sentence. The legacy runtime joined English prose
 * into one textarea, so an operator could not tell "added" from "was already a
 * member" from "that project has no such role" without reading every line — and
 * the three call for three different next actions, or for none.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';

import { t } from '@/shared/i18n';
import { ShortIds } from '@/shared/ui/IdText';
import { DataTable, type GridTableColumn } from '@/shared/ui/grid-table';
import { StatusChip, type StatusTone } from '@/shared/ui/status-chip';

import type { BulkInviteOutcome, BulkInviteResultRow } from './api/adminBulkInviteApi';

export interface BulkInviteResultsProps {
  readonly results: readonly BulkInviteResultRow[];
}

/**
 * The chip tone per outcome. `already_member` is NOT a warning: the operator
 * asked for the account to be in the project, and it is.
 */
function outcomeTone(outcome: BulkInviteOutcome): StatusTone {
  if (outcome === 'added') return 'success';
  if (outcome === 'already_member') return 'neutral';
  if (outcome === 'failed') return 'danger';
  return 'warning';
}

function outcomeLabel(outcome: BulkInviteOutcome): string {
  const labels: Record<BulkInviteOutcome, string> = {
    added: t('pages.admin.users.bulkInvite.outcome.added', 'Added'),
    already_member: t('pages.admin.users.bulkInvite.outcome.alreadyMember', 'Already a member'),
    unknown_user: t('pages.admin.users.bulkInvite.outcome.unknownUser', 'No such user'),
    unknown_project: t('pages.admin.users.bulkInvite.outcome.unknownProject', 'No such project'),
    unknown_role: t('pages.admin.users.bulkInvite.outcome.unknownRole', 'Role not defined here'),
    system_user: t('pages.admin.users.bulkInvite.outcome.systemUser', 'Service account'),
    personal_project: t('pages.admin.users.bulkInvite.outcome.personalProject', 'Personal project'),
    failed: t('pages.admin.users.bulkInvite.outcome.failed', 'Failed'),
  };
  return labels[outcome];
}

// The id is the fallback, not a blank: a pair whose account or project could
// not be resolved carries an empty name, and an empty cell would read as a
// rendering fault rather than as the refusal the chip beside it states.
// `id 42`, not `#42`: R-T1's raw-colour rule reads a `#` in front of digits as
// a hex literal (theme-gate), and the word is clearer to an operator anyway.
function columns(): readonly GridTableColumn<BulkInviteResultRow>[] {
  return [
    {
      field: 'user',
      label: t('pages.admin.users.bulkInvite.column.user', 'User'),
      width: 'minmax(8rem, 1fr)',
      render: (result) => <ShortIds text={result.user_email === '' ? `id ${result.user_id}` : result.user_email} />,
    },
    {
      field: 'project',
      label: t('pages.admin.users.bulkInvite.column.project', 'Project'),
      width: 'minmax(8rem, 1fr)',
      render: (result) => (
        <ShortIds text={result.project_name === '' ? `id ${result.project_id}` : result.project_name} />
      ),
    },
    {
      field: 'outcome',
      label: t('pages.admin.users.bulkInvite.column.outcome', 'Outcome'),
      width: 'minmax(9rem, 1fr)',
      render: (result) => (
        <span title={result.msg}>
          <StatusChip variant="chip" tone={outcomeTone(result.outcome)} label={outcomeLabel(result.outcome)} />
        </span>
      ),
    },
  ];
}

const resultKey = (result: BulkInviteResultRow): string => `${result.user_id}:${result.project_id}`;

export function BulkInviteResults({ results }: BulkInviteResultsProps): ReactNode {
  if (results.length === 0) return null;
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', maxHeight: '18rem' }} data-testid="bulk-invite-results">
      <DataTable
        label={t('pages.admin.users.bulkInvite.resultsLabel', 'Bulk invite results')}
        columns={columns()}
        rows={results}
        getRowKey={resultKey}
      />
    </Box>
  );
}
