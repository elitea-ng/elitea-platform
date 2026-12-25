/**
 * The history of the mode and the would-deny events (ADR-0039 Amendment 2,
 * issue 4133): two paged tables under the state of the Overview.
 */
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import LinearProgress from '@mui/material/LinearProgress';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { GridTable, GridTableBody, GridTableHeader, GridTableRow, type GridTableColumn } from '@/shared/ui/grid-table';
import { StatusChip } from '@/shared/ui/status-chip';
import { ShortIds } from '@/shared/ui/IdText';

import {
  OVERVIEW_PAGE_SIZE,
  useCredentialGovernanceChanges,
  useCredentialGovernanceWouldDeny,
  type CredentialGovernanceChange,
} from './api/credentialGovernanceApi';
import { governanceFailure } from './api/adminAgentGovernanceApi';
import { changeStateLabel, changeStateTone, modeLabel, reasonLabel } from './credentialGovernanceCopy';
import { governanceTime } from './agentGovernanceModel';
import { AdminPager } from './AdminPager';
import { SecurityPanel } from './SecurityPanel';

interface WouldDenyRow {
  readonly id: string;
  readonly project: string;
  readonly version: string;
  readonly toolkit: string | undefined;
  readonly reasons: readonly string[];
  readonly lastSeen: string;
  readonly occurrences: number;
}

function Table<Row extends { readonly id: string }>({
  stem,
  label,
  rows,
  columns,
  empty,
}: {
  readonly stem: string;
  readonly label: string;
  readonly rows: readonly Row[];
  readonly columns: readonly GridTableColumn<Row>[];
  readonly empty: string;
}): ReactNode {
  const template = columns.map((column) => column.width ?? '1fr').join(' ');
  return (
    <Box component="section" tabIndex={0} aria-label={label} sx={{ overflowX: 'auto' }}>
      <GridTable
        isEmpty={rows.length === 0}
        emptyMessage={empty}
        data-testid={rows.length === 0 ? `${stem}-empty` : `${stem}-table`}
      >
        <GridTableHeader columns={columns} gridTemplateColumns={template} />
        <GridTableBody>
          {rows.map((row) => (
            <GridTableRow
              key={row.id}
              row={row}
              columns={columns}
              gridTemplateColumns={template}
              data-testid={`${stem}-row-${row.id}`}
            />
          ))}
        </GridTableBody>
      </GridTable>
    </Box>
  );
}

/** A cell that shows all of its text: a plain string is cut to one line. */
function wrapped(text: string): ReactNode {
  return (
    <Typography variant="bodyMedium" sx={{ overflowWrap: 'anywhere' }}>
      <ShortIds text={text} />
    </Typography>
  );
}

const CHANGE_COLUMNS: readonly GridTableColumn<CredentialGovernanceChange>[] = [
  {
    field: 'when',
    label: t('pages.admin.credentialGovernance.history.when', 'Proposed'),
    width: '14rem',
    render: (row) => governanceTime(row.proposed_at),
  },
  {
    field: 'move',
    label: t('pages.admin.credentialGovernance.history.move', 'Change'),
    width: '12rem',
    render: (row) =>
      row.from_mode === undefined || row.from_mode === ''
        ? t('pages.admin.credentialGovernance.history.first', 'Set to {{to}}', { to: modeLabel(row.to_mode) })
        : t('pages.admin.credentialGovernance.history.fromTo', '{{from}} to {{to}}', {
            from: modeLabel(row.from_mode),
            to: modeLabel(row.to_mode),
          }),
  },
  {
    field: 'state',
    label: t('pages.admin.credentialGovernance.history.state', 'State'),
    width: '12rem',
    render: (row) => (
      <StatusChip variant="chip" tone={changeStateTone(row.state)} label={changeStateLabel(row.state)} />
    ),
  },
  {
    field: 'people',
    label: t('pages.admin.credentialGovernance.history.people', 'People'),
    width: 'minmax(10rem, 1fr)',
    render: (row) =>
      wrapped(
        row.confirmed_by === undefined || row.confirmed_by === ''
          ? t('pages.admin.credentialGovernance.history.proposer', 'Proposed by {{user}}', { user: row.proposed_by })
          : t('pages.admin.credentialGovernance.history.both', 'Proposed by {{proposer}}, decided by {{decider}}', {
              proposer: row.proposed_by,
              decider: row.confirmed_by,
            }),
      ),
  },
  {
    field: 'note',
    label: t('pages.admin.credentialGovernance.history.note', 'Note'),
    width: 'minmax(14rem, 2fr)',
    render: (row) => wrapped(row.note),
  },
];

const DENY_COLUMNS: readonly GridTableColumn<WouldDenyRow>[] = [
  {
    field: 'agent',
    label: t('pages.admin.credentialGovernance.wouldDeny.agent', 'Agent version'),
    width: 'minmax(12rem, 1fr)',
    render: (row) => (
      <ShortIds
        text={t('pages.admin.credentialGovernance.wouldDeny.where', 'Version {{version}}, project {{project}}{{toolkit}}', {
          version: row.version,
          project: row.project,
          toolkit:
            row.toolkit === undefined
              ? ''
              : t('pages.admin.credentialGovernance.wouldDeny.toolkit', ', toolkit {{toolkit}}', {
                  toolkit: row.toolkit,
                }),
        })}
      />
    ),
  },
  {
    field: 'reasons',
    label: t('pages.admin.credentialGovernance.wouldDeny.reasons', 'Why Enforce would refuse'),
    width: 'minmax(16rem, 2fr)',
    render: (row) => wrapped(row.reasons.map(reasonLabel).join('; ')),
  },
  {
    field: 'seen',
    label: t('pages.admin.credentialGovernance.wouldDeny.seen', 'Last seen'),
    width: '14rem',
    render: (row) => governanceTime(row.lastSeen),
  },
  {
    field: 'count',
    label: t('pages.admin.credentialGovernance.wouldDeny.count', 'Times'),
    width: '6rem',
    render: (row) => String(row.occurrences),
  },
];

function Failure({ stem, error }: { readonly stem: string; readonly error: unknown }): ReactNode {
  const failure = governanceFailure(error);
  return (
    <Alert severity={failure === 'error' ? 'error' : 'info'} data-testid={`${stem}-failure`}>
      {failure === 'forbidden'
        ? t('pages.admin.credentialGovernance.forbidden', 'Your roles do not let you read this.')
        : t('pages.admin.credentialGovernance.loadError', 'This could not be loaded.')}
    </Alert>
  );
}

export function CredentialGovernanceHistory({
  offset,
  onOffset,
}: {
  readonly offset: number;
  readonly onOffset: (next: number) => void;
}): ReactNode {
  const query = useCredentialGovernanceChanges(offset);
  const title = t('pages.admin.credentialGovernance.history.title', 'History');
  return (
    <SecurityPanel title={title} testId="credential-governance-history">
      {query.isLoading ? <LinearProgress aria-label={title} /> : null}
      {query.error === null ? null : <Failure stem="credential-governance-history" error={query.error} />}
      {query.data === undefined ? null : (
        <>
          <Table
            stem="credential-governance-history"
            label={title}
            rows={query.data.changes}
            columns={CHANGE_COLUMNS}
            empty={t('pages.admin.credentialGovernance.history.empty', 'The mode has not been changed yet.')}
          />
          <AdminPager
            testId="credential-governance-history-pager"
            offset={offset}
            pageSize={OVERVIEW_PAGE_SIZE}
            shown={query.data.changes.length}
            total={query.data.total}
            onOffset={onOffset}
          />
        </>
      )}
    </SecurityPanel>
  );
}

export function CredentialGovernanceWouldDeny({
  offset,
  reason,
  onOffset,
}: {
  readonly offset: number;
  readonly reason: string;
  readonly onOffset: (next: number) => void;
}): ReactNode {
  const query = useCredentialGovernanceWouldDeny(offset, reason);
  const title = t('pages.admin.credentialGovernance.wouldDeny.title', 'Would-deny events');
  const rows: WouldDenyRow[] =
    query.data?.would_deny.map((row) => ({
      id: `${row.project_id}:${row.application_version_id}:${row.toolkit_id ?? ''}:${row.reasons.join(',')}`,
      project: row.project_id,
      version: row.application_version_id,
      toolkit: row.toolkit_id ?? undefined,
      reasons: row.reasons,
      lastSeen: row.last_seen,
      occurrences: row.occurrences,
    })) ?? [];
  return (
    <SecurityPanel title={title} testId="credential-governance-would-deny">
      <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
        {t(
          'pages.admin.credentialGovernance.wouldDeny.help',
          'In Audit only, what Enforce would have refused at admission in the last 7 days. An empty list is no proof: the check does not cover each call.',
        )}
      </Typography>
      {query.isLoading ? <LinearProgress aria-label={title} /> : null}
      {query.error === null ? null : <Failure stem="credential-governance-would-deny" error={query.error} />}
      {query.data === undefined ? null : (
        <>
          <Table
            stem="credential-governance-would-deny"
            label={title}
            rows={rows}
            columns={DENY_COLUMNS}
            empty={t('pages.admin.credentialGovernance.wouldDeny.empty', 'Nothing was recorded.')}
          />
          <AdminPager
            testId="credential-governance-would-deny-pager"
            offset={offset}
            pageSize={OVERVIEW_PAGE_SIZE}
            shown={query.data.would_deny.length}
            total={query.data.total}
            onOffset={onOffset}
          />
        </>
      )}
    </SecurityPanel>
  );
}
