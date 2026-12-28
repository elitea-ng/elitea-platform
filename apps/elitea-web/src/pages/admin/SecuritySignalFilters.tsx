/**
 * The filters of Console › Security signals › Signals (E5.4a, issue 2406): the
 * time range (whole days), category, type, severity, minimum confidence,
 * project, agent, actor role and triage state. Each change reads the list
 * again (the page debounces the typed fields); there is nothing to apply.
 * With a fixed project (the project view, E5.11) there is no project field.
 */
import type { ChangeEvent, ReactNode } from 'react';

import MenuItem from '@mui/material/MenuItem';
import TextField from '@mui/material/TextField';

import { t } from '@/shared/i18n';
import { FilterBar } from '@/shared/ui/filter-bar';

import {
  NO_SECURITY_SIGNAL_FILTERS,
  SIGNAL_TRIAGE_FILTERS,
  type SecuritySignalFilters,
} from './api/securitySignalListApi';
import { confidenceLabel, severityLabel, triageLabel } from './securitySignalLabels';
import { SIGNAL_SEVERITIES } from './securityOverviewModel';

/** The categories of the signal taxonomy (`libs/jsonschema/audit/v1/signal-taxonomy.json`). */
const CATEGORIES = [
  'access',
  'content',
  'derived',
  'device',
  'egress',
  'platform',
  'resource',
  'sandbox',
  'tool',
] as const;
const CONFIDENCES = ['low', 'medium', 'high'] as const;
const ROLES = ['subject', 'affected'] as const;

type Field = keyof SecuritySignalFilters;

interface Choice {
  readonly value: string;
  readonly label: string;
}

interface SelectSpec {
  readonly field: Field;
  readonly hidden?: boolean;
  readonly label: string;
  readonly all: string;
  readonly choices: readonly Choice[];
}

function roleChoice(role: (typeof ROLES)[number]): Choice {
  return role === 'affected'
    ? { value: role, label: t('pages.admin.securitySignals.filter.roleAffected', 'Affected (met it in a run)') }
    : { value: role, label: t('pages.admin.securitySignals.filter.roleSubject', 'Source (did it)') };
}

function triageChoice(state: (typeof SIGNAL_TRIAGE_FILTERS)[number]): Choice {
  return state === 'open'
    ? { value: state, label: t('pages.admin.securitySignals.filter.triageOpen', 'Open (new or acknowledged)') }
    : { value: state, label: triageLabel(state) };
}

function selects(fixedProject: boolean): readonly SelectSpec[] {
  return [
    {
      field: 'platform',
      hidden: fixedProject,
      label: t('pages.admin.securitySignals.filter.platform', 'Platform signals'),
      all: t('pages.admin.securitySignals.filter.platformDefault', 'By the project field'),
      choices: [
        {
          value: 'include',
          label: t('pages.admin.securitySignals.filter.platformInclude', 'Include (alone with no project)'),
        },
      ],
    },
    {
      field: 'category',
      label: t('pages.admin.securitySignals.filter.category', 'Category'),
      all: t('pages.admin.securitySignals.filter.allCategories', 'All categories'),
      choices: CATEGORIES.map((value) => ({ value, label: value })),
    },
    {
      field: 'severity',
      label: t('pages.admin.securitySignals.filter.severity', 'Severity'),
      all: t('pages.admin.securitySignals.filter.allSeverities', 'All severities'),
      choices: SIGNAL_SEVERITIES.map((value) => ({ value, label: severityLabel(value) })),
    },
    {
      field: 'minConfidence',
      label: t('pages.admin.securitySignals.filter.minConfidence', 'Minimum confidence'),
      all: t('pages.admin.securitySignals.filter.anyConfidence', 'Any'),
      choices: CONFIDENCES.map((value) => ({ value, label: confidenceLabel(value) })),
    },
    {
      field: 'actorRole',
      label: t('pages.admin.securitySignals.filter.actorRole', 'Actor role'),
      all: t('pages.admin.securitySignals.filter.anyRole', 'Any role'),
      choices: ROLES.map(roleChoice),
    },
    {
      field: 'triage',
      label: t('pages.admin.securitySignals.filter.triage', 'Triage state'),
      all: t('pages.admin.securitySignals.filter.anyTriage', 'Any state'),
      choices: SIGNAL_TRIAGE_FILTERS.map(triageChoice),
    },
  ];
}

/** Whether any filter narrows the list. */
export function securitySignalsFiltered(filters: SecuritySignalFilters): boolean {
  return Object.values(filters).some((value) => value !== '');
}

export interface SecuritySignalFilterBarProps {
  readonly filters: SecuritySignalFilters;
  readonly onChange: (filters: SecuritySignalFilters) => void;
  /** The page shows one project: no project field. */
  readonly fixedProject: boolean;
  /** The id fields that hold something that is not an id. */
  readonly invalid: readonly string[];
}

/** As wide as the label needs, with room for the arrow, and never narrower than 10rem. */
const selectSx = (label: string) => ({ minWidth: `${Math.max(10, Math.ceil(label.length * 0.62) + 4)}rem` });
const textSx = { width: '9rem' };

export function SecuritySignalFilterBar({
  filters,
  onChange,
  fixedProject,
  invalid,
}: SecuritySignalFilterBarProps): ReactNode {
  const set =
    (field: Field) =>
    (event: ChangeEvent<HTMLInputElement>): void => {
      onChange({ ...filters, [field]: event.target.value });
    };
  const days = [
    { field: 'from', label: t('pages.admin.securitySignals.filter.from', 'From') },
    { field: 'to', label: t('pages.admin.securitySignals.filter.to', 'To') },
  ] as const;
  const typed = [
    { field: 'type', label: t('pages.admin.securitySignals.filter.type', 'Type'), shown: true },
    { field: 'project', label: t('pages.admin.securitySignals.filter.project', 'Project id'), shown: !fixedProject },
    { field: 'agent', label: t('pages.admin.securitySignals.filter.agent', 'Agent id'), shown: true },
  ] as const;
  return (
    <FilterBar
      aria-label={t('pages.admin.securitySignals.filter.group', 'Signal filters')}
      clear={
        securitySignalsFiltered(filters)
          ? {
              onClear: () => onChange(NO_SECURITY_SIGNAL_FILTERS),
              label: t('pages.admin.securitySignals.filter.showAll', 'Show all signals'),
              'data-testid': 'security-signals-show-all',
            }
          : undefined
      }
      data-testid="security-signals-filters"
    >
      {days.map(({ field, label }) => (
        <TextField
          key={field}
          type="date"
          size="small"
          label={label}
          value={filters[field]}
          onChange={set(field)}
          slotProps={{ inputLabel: { shrink: true }, htmlInput: { 'data-testid': `security-signals-${field}` } }}
        />
      ))}
      {selects(fixedProject)
        .filter((spec) => spec.hidden !== true)
        .map((spec) => (
          <TextField
            key={spec.field}
            select
            size="small"
            label={spec.label}
            value={filters[spec.field]}
            onChange={set(spec.field)}
            sx={selectSx(spec.label)}
            slotProps={{ htmlInput: { 'data-testid': `security-signals-${spec.field}` } }}
          >
            <MenuItem value="">{spec.all}</MenuItem>
            {spec.choices.map((choice) => (
              <MenuItem key={choice.value} value={choice.value}>
                {choice.label}
              </MenuItem>
            ))}
          </TextField>
        ))}
      {typed
        .filter((spec) => spec.shown)
        .map(({ field, label }) => (
          <TextField
            key={field}
            size="small"
            label={label}
            value={filters[field]}
            onChange={set(field)}
            sx={textSx}
            error={invalid.includes(field)}
            helperText={
              invalid.includes(field) ? t('pages.admin.securitySignals.filter.notAnId', 'Not an id') : undefined
            }
            slotProps={{ htmlInput: { 'data-testid': `security-signals-${field}` } }}
          />
        ))}
    </FilterBar>
  );
}
