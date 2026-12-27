/**
 * The table of Console › Security › Access history (R3.17, issue 2621). The name
 * the person filter keeps a row for is a control that filters the history to
 * that person; every other name is text, since filtering by it would take the
 * row away. Read-only: nothing here writes.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Link from '@mui/material/Link';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { ShortIds } from '@/shared/ui/IdText';
import { DataTable, type GridTableColumn } from '@/shared/ui/grid-table';

import { historyTime, kindLabel, type AccessHistoryLine, type AccessHistoryRow } from './accessHistoryRows';
import type { AccessHistoryPerson } from './api/adminAccessHistoryApi';

const NONE = '—';

const mutedSx = { color: 'role.textMuted' } as const;

interface PersonProps {
  readonly person: AccessHistoryPerson | null;
  /** The person the filter keeps this row for: only that name filters. */
  readonly filterPerson: AccessHistoryPerson | null;
  readonly onPick: (person: AccessHistoryPerson) => void;
}

function Person({ person, filterPerson, onPick }: PersonProps): ReactNode {
  if (person === null) return NONE;
  if (person.id !== filterPerson?.id) return person.label;
  return (
    <Link
      component="button"
      type="button"
      variant="bodyMedium"
      onClick={() => onPick(person)}
      // The name starts with "Show": a person's own name must not read as a
      // control that writes ("Test user", "New person").
      aria-label={t('pages.admin.accessHistory.onlyThisPerson', 'Show only entries about {{who}}', {
        who: person.label,
      })}
      sx={{ textAlign: 'start' }}
      data-testid={`access-history-person-link-${person.id}`}
    >
      <ShortIds text={person.label} />
    </Link>
  );
}

function Lines({ lines }: { readonly lines: readonly AccessHistoryLine[] }): ReactNode {
  // The index is part of the key: two lines of one row can read the same.
  return lines.map(({ text, timed }, index) => (
    <Typography
      key={`${index}-${text}`}
      variant="bodySmall"
      component="div"
      sx={mutedSx}
      data-testid={timed === true ? 'admin-access-history-time' : undefined}
    >
      {text}
    </Typography>
  ));
}

export interface AccessHistoryTableProps {
  readonly rows: readonly AccessHistoryRow[];
  readonly onPick: (person: AccessHistoryPerson) => void;
}

function historyColumns(onPick: AccessHistoryTableProps['onPick']): GridTableColumn<AccessHistoryRow>[] {
  return [
    {
      field: 'when',
      label: t('pages.admin.accessHistory.column.when', 'When'),
      width: '11rem',
      render: (row) =>
        row.at === '' ? NONE : <span data-testid="admin-access-history-time">{historyTime(row.at)}</span>,
    },
    {
      field: 'kind',
      label: t('pages.admin.accessHistory.column.kind', 'Kind'),
      width: '8rem',
      hideBelow: 900,
      render: (row) => kindLabel(row.kind),
    },
    {
      field: 'about',
      label: t('pages.admin.accessHistory.column.about', 'About'),
      width: 'minmax(8rem, 1fr)',
      render: (row) =>
        row.subject === null ? (
          <ShortIds text={row.subjectText ?? NONE} />
        ) : (
          <Person person={row.subject} filterPerson={row.filterPerson} onPick={onPick} />
        ),
    },
    {
      field: 'change',
      label: t('pages.admin.accessHistory.column.change', 'What happened'),
      width: 'minmax(12rem, 2fr)',
      render: (row) => (
        <Box sx={{ minWidth: 0 }}>
          <Typography variant="bodyMedium" component="div">
            {row.change}
          </Typography>
          <Lines lines={row.details} />
        </Box>
      ),
    },
    {
      field: 'by',
      label: t('pages.admin.accessHistory.column.by', 'By'),
      width: 'minmax(8rem, 1fr)',
      hideBelow: 760,
      render: (row) => <Person person={row.actor} filterPerson={row.filterPerson} onPick={onPick} />,
    },
    {
      field: 'source',
      label: t('pages.admin.accessHistory.column.source', 'Source'),
      width: '8rem',
      hideBelow: 1100,
      render: (row) => row.source || NONE,
    },
    {
      field: 'reason',
      label: t('pages.admin.accessHistory.column.reason', 'Reason'),
      width: 'minmax(8rem, 1fr)',
      hideBelow: 1200,
      render: (row) => (row.reason.length === 0 ? NONE : <Lines lines={row.reason.map((text) => ({ text }))} />),
    },
  ];
}

const historyKey = (row: AccessHistoryRow): string => row.key;

export function AccessHistoryTable({ rows, onPick }: AccessHistoryTableProps): ReactNode {
  return (
    <DataTable
      label={t('pages.admin.accessHistory.title', 'Access history')}
      columns={historyColumns(onPick)}
      rows={rows}
      getRowKey={historyKey}
      getRowTestId={(row) => `access-history-row-${row.key}`}
      getRowData={(row) => ({ 'data-kind': row.kind })}
      data-testid="access-history-table"
    />
  );
}
