/**
 * The filters of Admin › Security › Access history (R3.17, issue 2621): the
 * person an entry is about, its kind, and a period of whole days. Each change
 * reads the history again; there is nothing to apply.
 */
import type { ChangeEvent, ReactNode } from 'react';

import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import MenuItem from '@mui/material/MenuItem';
import TextField from '@mui/material/TextField';

import { t } from '@/shared/i18n';

import { kindLabel } from './accessHistoryRows';
import {
  NO_ACCESS_HISTORY_FILTERS,
  type AccessHistoryFilters,
  type AccessHistoryKind,
  type AccessHistoryPerson,
} from './api/adminAccessHistoryApi';

const KINDS: readonly AccessHistoryKind[] = ['role_grant', 'elevation', 'central_override', 'access_review_export'];

export interface AccessHistoryFilterBarProps {
  readonly filters: AccessHistoryFilters;
  readonly people: readonly AccessHistoryPerson[];
  readonly onChange: (filters: AccessHistoryFilters) => void;
}

const personSx = { minWidth: '14rem' };
const kindSx = { minWidth: '11rem' };

/** Whether any filter narrows the history. */
export function accessHistoryFiltered(filters: AccessHistoryFilters): boolean {
  return Object.values(filters).some((value) => value !== '');
}

export function AccessHistoryFilterBar({ filters, people, onChange }: AccessHistoryFilterBarProps): ReactNode {
  const set =
    (field: keyof AccessHistoryFilters) =>
    (event: ChangeEvent<HTMLInputElement>): void => {
      onChange({ ...filters, [field]: event.target.value });
    };
  const days = [
    { field: 'from', label: t('pages.admin.accessHistory.filter.from', 'From') },
    { field: 'to', label: t('pages.admin.accessHistory.filter.to', 'To') },
  ] as const;
  return (
    <Box
      // Top-aligned: the person field's help line must not move it above the others.
      sx={{ display: 'flex', flexWrap: 'wrap', gap: 1.5, alignItems: 'flex-start' }}
      data-testid="access-history-filters"
    >
      <TextField
        select
        size="small"
        label={t('pages.admin.accessHistory.filter.person', 'Person')}
        helperText={t('pages.admin.accessHistory.filter.personHelp', 'Whom an entry is about, or who made an override')}
        value={filters.person}
        onChange={set('person')}
        sx={personSx}
        slotProps={{ htmlInput: { 'data-testid': 'access-history-person' } }}
      >
        <MenuItem value="">{t('pages.admin.accessHistory.filter.everyone', 'Everyone')}</MenuItem>
        {people.map((person) => (
          <MenuItem key={person.id} value={String(person.id)}>
            {person.label}
          </MenuItem>
        ))}
      </TextField>
      <TextField
        select
        size="small"
        label={t('pages.admin.accessHistory.filter.kind', 'Kind')}
        value={filters.kind}
        onChange={set('kind')}
        sx={kindSx}
        slotProps={{ htmlInput: { 'data-testid': 'access-history-kind' } }}
      >
        <MenuItem value="">{t('pages.admin.accessHistory.filter.allKinds', 'All kinds')}</MenuItem>
        {KINDS.map((kind) => (
          <MenuItem key={kind} value={kind}>
            {kindLabel(kind)}
          </MenuItem>
        ))}
      </TextField>
      {days.map(({ field, label }) => (
        <TextField
          key={field}
          type="date"
          size="small"
          label={label}
          value={filters[field]}
          onChange={set(field)}
          slotProps={{ inputLabel: { shrink: true }, htmlInput: { 'data-testid': `access-history-${field}` } }}
        />
      ))}
      {accessHistoryFiltered(filters) ? (
        <Button
          size="small"
          onClick={() => onChange(NO_ACCESS_HISTORY_FILTERS)}
          sx={{ mt: 0.5 }}
          data-testid="access-history-show-all"
        >
          {t('pages.admin.accessHistory.filter.showAll', 'Show all entries')}
        </Button>
      ) : null}
    </Box>
  );
}
