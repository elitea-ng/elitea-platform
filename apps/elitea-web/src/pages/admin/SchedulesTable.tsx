/**
 * The Schedules tab's table (issue #1369).
 *
 * The console's shared `DataTable` (issue 4789): two columns are interactive
 * controls (a switch and an inline text editor) bound to a write, and the row
 * count is a dozen, not pages. The order is the page's: a click on a header
 * asks the page to sort.
 */
import { useCallback, useEffect, useRef, useState } from 'react';

import Link from '@mui/material/Link';
import Switch from '@mui/material/Switch';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';
import { useTheme } from '@mui/material/styles';

import { monoFontFamily } from '@/shared/brand/typeScale';
import { t } from '@/shared/i18n';
import { DataTable, formatDateTime, type GridTableColumn } from '@/shared/ui/grid-table';

import type { AdminRoutineRow } from './api/adminSchedulesApi';
import type { ScheduleSort, ScheduleSortField } from './useAdminSchedulesPage';

function formatTime(value: string | null, absent: string): string {
  return value === null ? absent : formatDateTime(value);
}

/** `null` is "Never", not an em dash: a routine that has never run is a fact an operator looks for. */
function formatLastRun(row: AdminRoutineRow): string {
  const when = formatTime(row.last_run_at, t('pages.admin.schedules.neverRun', 'Never'));
  if (row.last_outcome === null || row.last_outcome === 'ok') return when;
  return `${when} (${row.last_outcome})`;
}

/** A cron text such as `* * * * *` has spaces; it still reads as one line. */
export const SCHEDULE_TEXT_SX = { fontFamily: monoFontFamily, whiteSpace: 'nowrap' } as const;

function ScheduleCell({
  row,
  onScheduleChange,
  isSaving,
}: {
  readonly row: AdminRoutineRow;
  readonly onScheduleChange: ((routine: AdminRoutineRow, schedule: string) => void) | undefined;
  readonly isSaving: boolean;
}) {
  const [draft, setDraft] = useState<string | null>(null);
  const inputRef = useRef<HTMLInputElement>(null);
  const theme = useTheme();

  // Focused programmatically rather than with `autoFocus`: the editor exists
  // only because the operator just clicked the schedule.
  useEffect(() => {
    if (draft !== null) inputRef.current?.focus();
  }, [draft]);

  // Enter commits and closes the editor, and closing it blurs the input, whose
  // onBlur still holds the old draft: without this guard the same edit is sent
  // twice and the second PUT answers 409 "changed while editing".
  const committedRef = useRef(false);
  const open = useCallback((schedule: string) => {
    committedRef.current = false;
    setDraft(schedule);
  }, []);
  const commit = useCallback(() => {
    if (draft === null || !onScheduleChange || committedRef.current) return;
    committedRef.current = true;
    onScheduleChange(row, draft);
    setDraft(null);
  }, [draft, onScheduleChange, row]);

  const overridden = row.schedule_override !== null;
  const label = overridden
    ? t('pages.admin.schedules.customised', 'Custom (default {{schedule}})', {
        schedule: row.default_schedule,
      })
    : t('pages.admin.schedules.usingDefault', 'Default');

  const value = !onScheduleChange ? (
    <Typography variant="bodySmall" sx={SCHEDULE_TEXT_SX}>
      {row.schedule}
    </Typography>
  ) : draft === null ? (
    <Link component="button" type="button" underline="hover" onClick={() => open(row.schedule)} sx={SCHEDULE_TEXT_SX}>
      {row.schedule}
    </Link>
  ) : (
    <TextField
      inputRef={inputRef}
      size="small"
      value={draft}
      disabled={isSaving}
      label={t('pages.admin.schedules.scheduleLabel', 'Schedule (interval or cron)')}
      helperText={t(
        'pages.admin.schedules.scheduleHelp',
        'An interval such as 30m or 6h, or five cron fields. Empty restores the default.',
      )}
      slotProps={{
        htmlInput: {
          'aria-label': t('pages.admin.schedules.scheduleLabel', 'Schedule (interval or cron)'),
          style: { fontFamily: theme.typography.fontFamilyMono },
        },
      }}
      onChange={(event) => setDraft(event.target.value)}
      onBlur={commit}
      onKeyDown={(event) => {
        if (event.key === 'Enter') commit();
        // Escape ABANDONS rather than committing; blur is the save.
        if (event.key === 'Escape') {
          committedRef.current = true;
          setDraft(null);
        }
      }}
    />
  );

  return (
    <div>
      {value}
      <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} component="div">
        {label}
      </Typography>
    </div>
  );
}

export interface SchedulesTableProps {
  readonly rows: readonly AdminRoutineRow[];
  readonly sort: ScheduleSort;
  readonly onSort: (field: ScheduleSortField) => void;
  /** `undefined` => the server would refuse the write, so the switch is disabled. */
  readonly onToggleEnabled: ((routine: AdminRoutineRow) => void) | undefined;
  /** `undefined` => the schedule renders as text rather than as an editor. */
  readonly onScheduleChange: ((routine: AdminRoutineRow, schedule: string) => void) | undefined;
  readonly isSaving: boolean;
}

const SORT_FIELDS: readonly ScheduleSortField[] = ['id', 'last_run_at', 'next_run_at'];

function sortFieldOf(field: string): ScheduleSortField | undefined {
  return SORT_FIELDS.find((candidate) => candidate === field);
}

const routineKey = (row: AdminRoutineRow): string => row.id;

export function SchedulesTable({
  rows,
  sort,
  onSort,
  onToggleEnabled,
  onScheduleChange,
  isSaving,
}: SchedulesTableProps) {
  const columns: GridTableColumn<AdminRoutineRow>[] = [
    {
      field: 'id',
      label: t('pages.admin.schedules.column.name', 'Name'),
      width: 'minmax(10rem, 1.2fr)',
      sortable: true,
      render: (row) => (
        <div>
          <Typography component="span" variant="bodySmall" sx={{ fontFamily: monoFontFamily }}>
            {row.id}
          </Typography>
          <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} component="div">
            {row.description}
          </Typography>
        </div>
      ),
    },
    {
      field: 'schedule',
      label: t('pages.admin.schedules.column.schedule', 'Schedule'),
      width: 'minmax(12rem, 1.4fr)',
      render: (row) => <ScheduleCell row={row} onScheduleChange={onScheduleChange} isSaving={isSaving} />,
    },
    {
      field: 'active',
      label: t('pages.admin.schedules.column.active', 'Active'),
      width: '6rem',
      render: (row) => (
        <Switch
          size="small"
          checked={row.enabled}
          disabled={!onToggleEnabled || isSaving}
          onChange={() => onToggleEnabled?.(row)}
          slotProps={{
            input: {
              // i18next interpolation, NOT a template literal: a bundle
              // value carrying `{{name}}` beats the fallback.
              'aria-label': t('pages.admin.schedules.toggleLabel', 'Schedule enabled: {{name}}', { name: row.id }),
            },
          }}
        />
      ),
    },
    {
      field: 'last_run_at',
      label: t('pages.admin.schedules.column.lastRun', 'Last run'),
      width: 'minmax(10rem, 1fr)',
      sortable: true,
      hideBelow: 760,
      render: (row) => <span data-testid="admin-schedules-time">{formatLastRun(row)}</span>,
    },
    {
      field: 'next_run_at',
      label: t('pages.admin.schedules.column.nextRun', 'Next run'),
      width: 'minmax(10rem, 1fr)',
      sortable: true,
      hideBelow: 640,
      render: (row) => (
        <span data-testid="admin-schedules-time">
          {row.enabled
            ? formatTime(row.next_run_at, t('pages.admin.schedules.notPlanned', 'Not planned yet'))
            : t('pages.admin.schedules.off', 'Off')}
        </span>
      ),
    },
  ];

  return (
    <DataTable
      label={t('pages.admin.schedules.tableLabel', 'Schedules')}
      columns={columns}
      rows={rows}
      getRowKey={routineKey}
      // A switched-off routine is dimmed but never hidden: it is exactly what
      // an operator comes to this page to find.
      isRowMuted={(row) => !row.enabled}
      sort={sort}
      onSort={(field) => {
        const known = sortFieldOf(field);
        if (known !== undefined) onSort(known);
      }}
      emptyMessage={t('pages.admin.schedules.empty', 'No schedules match this search.')}
      data-testid="admin-schedules-table"
    />
  );
}
