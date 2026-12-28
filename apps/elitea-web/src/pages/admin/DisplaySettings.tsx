/**
 * Console › Platform texts › Display settings: the two values of the
 * `environment_settings` row (the sender name of system messages and how long
 * an error message stays on screen). A form with one Save button; nothing is
 * written on blur. Constraints come from the server's type schema.
 */
import { useEffect, useMemo, useState } from 'react';

import Alert from '@mui/material/Alert';
import Button from '@mui/material/Button';
import Stack from '@mui/material/Stack';

import { environmentFeature, type EnvironmentFieldDefinition } from '@/features/settings';
import type { AvailableConfigurationType, ConfigurationItem } from '@/shared/api/configurationsApi';
import { t } from '@/shared/i18n';

import { ENVIRONMENT_SECTION } from './platformTextsModel';

const { ENVIRONMENT_FIELD_DEFAULTS, ENVIRONMENT_FIELD_ORDER, buildFieldDefinition, parseFieldValue, validateFieldValue, EnvironmentFieldRow } =
  environmentFeature;

function fieldLabel(key: string, fallback: string): string {
  if (key === 'system_sender_name') return t('pages.admin.platformTexts.display.senderName', 'Sender name of system messages');
  if (key === 'error_toast_duration') return t('pages.admin.platformTexts.display.toastDuration', 'How long an error message stays (milliseconds)');
  return fallback;
}

/** The fields the server's schema declares, in the order the form shows them. */
export function displayFields(types: readonly AvailableConfigurationType[] | undefined): EnvironmentFieldDefinition[] {
  const schema = types?.find((entry) => entry.type === ENVIRONMENT_SECTION)?.config_schema;
  const data = (schema?.properties as Record<string, unknown> | undefined)?.data as Record<string, unknown> | undefined;
  const properties = (data?.properties as Record<string, unknown> | undefined) ?? {};
  return ENVIRONMENT_FIELD_ORDER.filter((key) => key in properties).map((key) => {
    const field = buildFieldDefinition(key, properties[key] as Record<string, unknown> | undefined, ENVIRONMENT_FIELD_DEFAULTS[key]);
    return { ...field, label: fieldLabel(key, field.label) };
  });
}

function shown(value: unknown): string {
  return typeof value === 'string' || typeof value === 'number' || typeof value === 'boolean' ? String(value) : '';
}

export interface DisplaySettingsProps {
  readonly types: readonly AvailableConfigurationType[] | undefined;
  readonly row: ConfigurationItem | undefined;
  readonly viewOnly: boolean;
  readonly isSaving: boolean;
  readonly serverError: string | undefined;
  readonly onSave: (data: Record<string, unknown>) => void;
}

export function DisplaySettings({ types, row, viewOnly, isSaving, serverError, onSave }: DisplaySettingsProps) {
  const fields = useMemo(() => displayFields(types), [types]);
  const saved = useMemo(() => {
    const out: Record<string, string> = {};
    for (const field of fields) out[field.key] = shown(row?.data[field.key] ?? field.defaultValue);
    return out;
  }, [fields, row]);
  const [draft, setDraft] = useState<Record<string, string>>(saved);
  const [errors, setErrors] = useState<Record<string, string>>({});
  useEffect(() => {
    setDraft(saved);
    setErrors({});
  }, [saved]);

  const dirty = fields.some((field) => draft[field.key] !== saved[field.key]);

  const submit = (): void => {
    const nextErrors: Record<string, string> = {};
    const data: Record<string, unknown> = {};
    for (const field of fields) {
      const raw = (draft[field.key] ?? '').trim();
      const problem = validateFieldValue(raw, field);
      if (problem !== null) nextErrors[field.key] = problem;
      else data[field.key] = parseFieldValue(raw, field.type);
    }
    setErrors(nextErrors);
    if (Object.keys(nextErrors).length === 0) onSave(data);
  };

  return (
    <Stack spacing={1.5} data-testid="platform-texts-display">
      {serverError !== undefined ? <Alert severity="error">{serverError}</Alert> : null}
      {fields.map((field) => (
        <EnvironmentFieldRow
          key={field.key}
          field={field}
          value={draft[field.key] ?? ''}
          disabled={viewOnly || isSaving}
          error={errors[field.key]}
          onChange={(key, value) => setDraft((current) => ({ ...current, [key]: value }))}
          onBlur={() => undefined}
          onRestore={(key) => setDraft((current) => ({ ...current, [key]: shown(fields.find((entry) => entry.key === key)?.defaultValue) }))}
        />
      ))}
      <Stack direction="row">
        <Button variant="contained" disabled={viewOnly || isSaving || !dirty} onClick={submit} data-testid="platform-texts-display-save">
          {t('pages.admin.platformTexts.display.save', 'Save')}
        </Button>
      </Stack>
    </Stack>
  );
}
