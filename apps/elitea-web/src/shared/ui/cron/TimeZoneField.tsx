/**
 * The time zone picker of a pipeline schedule (issue 3782): a searchable list of
 * IANA zone names, UTC first. Controlled; the caller owns the default (the
 * browser's zone for a new schedule, the stored zone, or UTC, for an existing
 * one).
 */
import { useMemo, type JSX } from 'react';

import Autocomplete from '@mui/material/Autocomplete';
import TextField from '@mui/material/TextField';

import { t } from '@/shared/i18n';
import { timeZoneOptions } from './timezone';

interface TimeZoneFieldProps {
  readonly value: string;
  readonly onChange: (zone: string) => void;
  readonly id?: string;
  readonly disabled?: boolean;
}

export function TimeZoneField(props: TimeZoneFieldProps): JSX.Element {
  const { value, onChange, id = 'schedule-timezone', disabled = false } = props;
  const options = useMemo(() => timeZoneOptions(value), [value]);
  const label = t('shared.ui.cron.timezone.label', 'Time zone');
  return (
    <Autocomplete<string, false, true>
      id={id}
      size="small"
      disableClearable
      disabled={disabled}
      options={options}
      value={value}
      onChange={(_event, next) => onChange(next)}
      sx={{ minWidth: 260 }}
      renderInput={params => (
        <TextField
          {...params}
          label={label}
          helperText={t('shared.ui.cron.timezone.help', 'The schedule runs at these clock times in this time zone.')}
          slotProps={{
            ...params.slotProps,
            htmlInput: { ...params.slotProps.htmlInput, 'data-testid': 'schedule-timezone-input' },
          }}
        />
      )}
    />
  );
}
