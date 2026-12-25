/**
 * The table of Admin › Security › Access history (R3.17, issue 2621). The name
 * the person filter keeps a row for is a control that filters the history to
 * that person; every other name is text, since filtering by it would take the
 * row away. Read-only: nothing here writes.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Link from '@mui/material/Link';
import Table from '@mui/material/Table';
import TableBody from '@mui/material/TableBody';
import TableCell from '@mui/material/TableCell';
import TableHead from '@mui/material/TableHead';
import TableRow from '@mui/material/TableRow';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { ShortIds } from '@/shared/ui/IdText';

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

interface RowProps {
  readonly row: AccessHistoryRow;
  readonly onPick: (person: AccessHistoryPerson) => void;
}

function HistoryRow({ row, onPick }: RowProps): ReactNode {
  return (
    <TableRow data-testid={`access-history-row-${row.key}`} data-kind={row.kind} sx={{ verticalAlign: 'top' }}>
      <TableCell>
        {row.at === '' ? NONE : <span data-testid="admin-access-history-time">{historyTime(row.at)}</span>}
      </TableCell>
      <TableCell>{kindLabel(row.kind)}</TableCell>
      <TableCell>
        {row.subject === null ? (
          <ShortIds text={row.subjectText ?? NONE} />
        ) : (
          <Person person={row.subject} filterPerson={row.filterPerson} onPick={onPick} />
        )}
      </TableCell>
      <TableCell>
        <Typography variant="bodyMedium" component="div">
          {row.change}
        </Typography>
        <Lines lines={row.details} />
      </TableCell>
      <TableCell>
        <Person person={row.actor} filterPerson={row.filterPerson} onPick={onPick} />
      </TableCell>
      <TableCell>{row.source || NONE}</TableCell>
      <TableCell>{row.reason.length === 0 ? NONE : <Lines lines={row.reason.map((text) => ({ text }))} />}</TableCell>
    </TableRow>
  );
}

export interface AccessHistoryTableProps {
  readonly rows: readonly AccessHistoryRow[];
  readonly onPick: (person: AccessHistoryPerson) => void;
}

export function AccessHistoryTable({ rows, onPick }: AccessHistoryTableProps): ReactNode {
  return (
    <Box sx={{ overflowX: 'auto', flexShrink: 0 }}>
      <Table
        size="small"
        aria-label={t('pages.admin.accessHistory.title', 'Access history')}
        data-testid="access-history-table"
      >
        <TableHead>
          <TableRow>
            <TableCell>{t('pages.admin.accessHistory.column.when', 'When')}</TableCell>
            <TableCell>{t('pages.admin.accessHistory.column.kind', 'Kind')}</TableCell>
            <TableCell>{t('pages.admin.accessHistory.column.about', 'About')}</TableCell>
            <TableCell>{t('pages.admin.accessHistory.column.change', 'What happened')}</TableCell>
            <TableCell>{t('pages.admin.accessHistory.column.by', 'By')}</TableCell>
            <TableCell>{t('pages.admin.accessHistory.column.source', 'Source')}</TableCell>
            <TableCell>{t('pages.admin.accessHistory.column.reason', 'Reason')}</TableCell>
          </TableRow>
        </TableHead>
        <TableBody>
          {rows.map((row) => (
            <HistoryRow key={row.key} row={row} onPick={onPick} />
          ))}
        </TableBody>
      </Table>
    </Box>
  );
}
