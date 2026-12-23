/**
 * The audit trail's filter bar: quick date presets, an explicit From/To range,
 * event type, project, user, an errors-only switch, Apply and Refresh.
 *
 * Everything here edits a DRAFT — see `useAdminAuditTrailPage`'s header for why
 * this surface does not query on every keystroke.
 *
 * `DateRangeField` is reused from `features/analytics`: same MUI
 * `DateTimePicker`, same controlled `Date` contract, and it already carries the
 * fix for the picker's silently-dead "Clear" button. Its date PRESETS are not
 * reused — those are four rolling day-count windows, while this page mixes
 * rolling clock windows with calendar days snapped to local midnight (see
 * `auditFormat.ts`).
 */
import { memo, useState } from 'react';

import RefreshOutlinedIcon from '@mui/icons-material/RefreshOutlined';
import SearchOutlinedIcon from '@mui/icons-material/SearchOutlined';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Chip from '@mui/material/Chip';
import FormControlLabel from '@mui/material/FormControlLabel';
import IconButton from '@mui/material/IconButton';
import MenuItem from '@mui/material/MenuItem';
import Switch from '@mui/material/Switch';
import TextField from '@mui/material/TextField';
import Tooltip from '@mui/material/Tooltip';
import { AdapterDateFns } from '@mui/x-date-pickers/AdapterDateFns';
import { LocalizationProvider } from '@mui/x-date-pickers/LocalizationProvider';

import { DateRangeField } from '@/features/analytics';
import type { AuditEventTypeEntry } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

import { eventTypesOfTab, useAuditEventTypes } from './api/auditEventTypesApi';
import { DATE_PRESETS } from './auditFormat';
import { AUDIT_VIA_FILTERS, auditViaLabel, isAuditViaFilter } from './auditVia';
import type { AuditDraftFilters, AuditTab } from './useAdminAuditTrailPage';

/**
 * Display names for the event types. Keyed by the wire value, so an event type
 * the server grows that this map has not learned still renders — as its raw
 * value, which is informative, rather than as a blank cell.
 */
export function eventTypeLabel(eventType: string): string {
  const labels: Record<string, string> = {
    api: t('pages.admin.audit.type.api', 'API'),
    socketio: t('pages.admin.audit.type.socketio', 'Socket.IO'),
    rpc: t('pages.admin.audit.type.rpc', 'RPC'),
    agent: t('pages.admin.audit.type.agent', 'Agent'),
    tool: t('pages.admin.audit.type.tool', 'Tool'),
    llm: t('pages.admin.audit.type.llm', 'LLM'),
    chat: t('pages.admin.audit.type.chat', 'Chat'),
    session: t('pages.admin.audit.type.session', 'Sign-in session'),
    retention: t('pages.admin.audit.type.retention', 'Retention'),
    legal_hold: t('pages.admin.audit.type.legalHold', 'Legal hold'),
    schedule: t('pages.admin.audit.type.schedule', 'Schedule'),
    admin_task: t('pages.admin.audit.type.adminTask', 'Admin Task'),
  };
  return labels[eventType] ?? eventType;
}

/** A filter option's text: the server's label key, a legacy type marked. */
function eventTypeOptionLabel(entry: AuditEventTypeEntry): string {
  const label = t(entry.label_key, eventTypeLabel(entry.event_type));
  return entry.legacy ? t('pages.admin.audit.filter.legacyType', '{{label}} (legacy)', { label }) : label;
}

/** Under the Type field when the type list could not be read. */
function typesUnavailableText(failed: boolean): string | undefined {
  return failed ? t('pages.admin.audit.filter.typesUnavailable', 'The type list could not be loaded.') : undefined;
}

export interface AuditTrailFiltersProps {
  readonly filters: AuditDraftFilters;
  readonly tab: AuditTab;
  readonly activePreset: string | null;
  readonly onChange: <TKey extends keyof AuditDraftFilters>(
    field: TKey,
    value: AuditDraftFilters[TKey],
  ) => void;
  readonly onPresetSelect: (label: string) => void;
  readonly onApply: () => void;
  readonly onRefresh: () => void;
}

export const AuditTrailFilters = memo(function AuditTrailFilters({
  filters,
  tab,
  activePreset,
  onChange,
  onPresetSelect,
  onApply,
  onRefresh,
}: AuditTrailFiltersProps) {
  // `DateRangeField` is an explicitly-opened picker, so the open state is the
  // caller's to hold.
  const [openPicker, setOpenPicker] = useState<'from' | 'to' | null>(null);

  // The types the server answers for this tab (listAuditEventTypes, ADR-0058
  // E10.8), legacy types last and marked: the reads refuse any other value.
  // Until the list arrives only "All" (and a type already chosen) is offered;
  // a failed read says so under the field.
  const eventTypes = useAuditEventTypes();
  const typeOptions = eventTypesOfTab(eventTypes.data ?? [], tab, filters.eventType);

  return (
    <Box
      sx={{ display: 'flex', flexDirection: 'column', gap: '0.5rem' }}
      onKeyDown={(event) => {
        if (event.key === 'Enter') onApply();
      }}
    >
      <Box sx={{ display: 'flex', alignItems: 'center', gap: '0.5rem', flexWrap: 'wrap' }}>
        {DATE_PRESETS.map((preset) => (
          <Chip
            key={preset.label}
            label={preset.label}
            size="small"
            variant={activePreset === preset.label ? 'filled' : 'outlined'}
            color={activePreset === preset.label ? 'primary' : 'default'}
            onClick={() => onPresetSelect(preset.label)}
          />
        ))}

        {/*
          `DateRangeField` does NOT provide its own localization context — it
          reads one, and MUI X throws outright when there is none. Its only
          other caller (`AnalyticsContainer`) supplies it at its own root, so
          this is the caller's job rather than something inherited from
          `AppProviders`. Omitting it takes the whole page down at render.
        */}
        <LocalizationProvider dateAdapter={AdapterDateFns}>
          <DateRangeField
            label={t('pages.admin.audit.filter.from', 'From')}
            value={filters.dateFrom}
            onChange={(value) => onChange('dateFrom', value)}
            open={openPicker === 'from'}
            onOpen={() => setOpenPicker('from')}
            onClose={() => setOpenPicker(null)}
            maxDateTime={filters.dateTo}
          />
          <DateRangeField
            label={t('pages.admin.audit.filter.to', 'To')}
            value={filters.dateTo}
            onChange={(value) => onChange('dateTo', value)}
            open={openPicker === 'to'}
            onOpen={() => setOpenPicker('to')}
            onClose={() => setOpenPicker(null)}
            minDateTime={filters.dateFrom}
          />
        </LocalizationProvider>

        <Button variant="elitea" color="primary" size="small" startIcon={<SearchOutlinedIcon />} onClick={onApply}>
          {t('pages.admin.audit.filter.apply', 'Apply')}
        </Button>

        <Tooltip title={t('pages.admin.audit.filter.refresh', 'Refresh')}>
          <IconButton
            size="small"
            onClick={onRefresh}
            aria-label={t('pages.admin.audit.filter.refresh', 'Refresh')}
          >
            <RefreshOutlinedIcon fontSize="small" />
          </IconButton>
        </Tooltip>
      </Box>

      <Box sx={{ display: 'flex', alignItems: 'center', gap: '0.75rem', flexWrap: 'wrap' }}>
        <TextField
          select
          size="small"
          label={t('pages.admin.audit.filter.type', 'Type')}
          value={filters.eventType}
          onChange={(event) => onChange('eventType', event.target.value)}
          error={eventTypes.isError}
          helperText={typesUnavailableText(eventTypes.isError)}
          sx={{ minWidth: '9rem' }}
        >
          <MenuItem value="">{t('pages.admin.audit.filter.allTypes', 'All')}</MenuItem>
          {typeOptions.map((entry) => (
            <MenuItem key={entry.event_type} value={entry.event_type}>
              {eventTypeOptionLabel(entry)}
            </MenuItem>
          ))}
        </TextField>

        <TextField
          size="small"
          label={t('pages.admin.audit.filter.project', 'Project')}
          value={filters.projectId}
          onChange={(event) => onChange('projectId', event.target.value)}
          slotProps={{ htmlInput: { inputMode: 'numeric' } }}
          sx={{ width: '8rem' }}
        />

        <TextField
          size="small"
          label={t('pages.admin.audit.filter.user', 'User')}
          value={filters.userId}
          onChange={(event) => onChange('userId', event.target.value)}
          slotProps={{ htmlInput: { inputMode: 'numeric' } }}
          sx={{ width: '8rem' }}
        />

        <TextField
          select
          size="small"
          label={t('pages.admin.audit.filter.madeBy', 'Made by')}
          value={filters.via}
          onChange={(event) => onChange('via', isAuditViaFilter(event.target.value) ? event.target.value : '')}
          sx={{ minWidth: '9rem' }}
        >
          <MenuItem value="">{t('pages.admin.audit.filter.anyone', 'Anyone')}</MenuItem>
          {AUDIT_VIA_FILTERS.map((via) => (
            <MenuItem key={via} value={via}>
              {auditViaLabel(via)}
            </MenuItem>
          ))}
        </TextField>

        <FormControlLabel
          control={
            <Switch
              size="small"
              checked={filters.onlyErrors}
              onChange={(event) => onChange('onlyErrors', event.target.checked)}
            />
          }
          label={t('pages.admin.audit.filter.errorsOnly', 'Errors only')}
        />
      </Box>
    </Box>
  );
});
