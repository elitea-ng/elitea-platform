/**
 * The fields of a Configuration form whose values come from a closed set, and
 * the number box (issue 4788): a choice shows the server's name for each value
 * (`enum_labels`), never the raw word; a list drawn from a closed set is a
 * group of checkboxes, with the values the server locks checked and fixed; a
 * number is as wide as its digits, with its unit beside it.
 */
import { useId } from 'react';

import Box from '@mui/material/Box';
import FormControlLabel from '@mui/material/FormControlLabel';
import FormGroup from '@mui/material/FormGroup';
import InputAdornment from '@mui/material/InputAdornment';
import MenuItem from '@mui/material/MenuItem';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BaseCheckbox } from '@/shared/ui/BaseCheckbox';

import type { AdminConfigField } from './api/adminConfigurationApi';
import { fieldLabel } from './configurationFields';

interface ChoiceProps {
  readonly field: AdminConfigField;
  readonly value: unknown;
  readonly disabled: boolean;
  readonly onChange: (key: string, next: unknown) => void;
}

/** The name of one value: the server's, or the word itself in sentence case. */
export function choiceLabel(field: AdminConfigField, option: string): string {
  const named = field.enum_labels?.[option];
  if (named !== undefined) return named;
  if (option === '') return '—';
  const words = option.replace(/[_-]+/g, ' ');
  return words.charAt(0).toUpperCase() + words.slice(1);
}

export function SelectField({ field, value, disabled, onChange }: ChoiceProps) {
  return (
    <TextField
      select
      size="small"
      label={fieldLabel(field)}
      helperText={field.description}
      value={typeof value === 'string' ? value : ''}
      disabled={disabled}
      onChange={(event) => {
        onChange(field.key, event.target.value);
      }}
      sx={{ maxWidth: '24rem' }}
    >
      {(field.enum ?? []).map((option) => (
        <MenuItem key={option} value={option}>
          {choiceLabel(field, option)}
        </MenuItem>
      ))}
    </TextField>
  );
}

/** The stored entries the closed set no longer offers: they stay in the list until the person removes them. */
function leftOver(field: AdminConfigField, value: unknown): string[] {
  const offered = new Set(field.items?.enum ?? []);
  return (Array.isArray(value) ? value : []).filter((entry): entry is string => typeof entry === 'string' && !offered.has(entry));
}

/** The options of a list drawn from a closed set, in the server's order, with the locked ones always in and the stored ones the set no longer offers kept. */
export function chosenOptions(field: AdminConfigField, value: unknown, option: string, on: boolean): string[] {
  const held = new Set(Array.isArray(value) ? value.filter((entry): entry is string => typeof entry === 'string') : []);
  for (const locked of Object.keys(field.enum_locked ?? {})) held.add(locked);
  if (on) held.add(option);
  else held.delete(option);
  for (const locked of Object.keys(field.enum_locked ?? {})) held.add(locked);
  return [...(field.items?.enum ?? []).filter((entry) => held.has(entry)), ...[...held].filter((entry) => !(field.items?.enum ?? []).includes(entry))];
}

export function ChoiceListField({ field, value, disabled, onChange }: ChoiceProps) {
  const held = new Set(Array.isArray(value) ? value : []);
  const locked = field.enum_locked ?? {};
  const idBase = useId();
  return (
    <Box component="fieldset" sx={{ border: 0, padding: 0, margin: 0, display: 'flex', flexDirection: 'column', gap: '0.375rem' }}>
      <Typography variant="headingSmall" component="legend">
        {fieldLabel(field)}
      </Typography>
      {field.description === undefined || field.description === '' ? null : (
        <Typography variant="bodySmall" color="text.secondary" component="div">
          {field.description}
        </Typography>
      )}
      <FormGroup sx={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fill, minmax(12rem, 1fr))' }}>
        {(field.items?.enum ?? []).map((option) => {
          const reason = locked[option];
          const reasonId = `${idBase}-${option}`;
          return (
            <Box key={option}>
              <FormControlLabel
                control={
                  <BaseCheckbox
                    size="small"
                    checked={held.has(option) || reason !== undefined}
                    disabled={disabled || reason !== undefined}
                    slotProps={reason === undefined ? undefined : { input: { 'aria-describedby': reasonId } }}
                    onChange={(event) => {
                      onChange(field.key, chosenOptions(field, value, option, event.target.checked));
                    }}
                  />
                }
                label={choiceLabel(field, option)}
              />
              {reason === undefined ? null : (
                <Typography id={reasonId} variant="bodySmall" color="text.secondary" component="div" sx={{ paddingLeft: 4 }}>
                  {reason}
                </Typography>
              )}
            </Box>
          );
        })}
        {leftOver(field, value).map((entry) => (
          <Box key={entry}>
            <FormControlLabel
              control={
                <BaseCheckbox
                  size="small"
                  checked
                  disabled={disabled}
                  slotProps={{ input: { 'aria-describedby': `${idBase}-gone-${entry}` } }}
                  onChange={(event) => {
                    onChange(field.key, chosenOptions(field, value, entry, event.target.checked));
                  }}
                />
              }
              label={entry}
            />
            <Typography id={`${idBase}-gone-${entry}`} variant="bodySmall" color="text.secondary" component="div" sx={{ paddingLeft: 4 }}>
              {t('pages.admin.configuration.choice.notOffered', 'Not offered any more')}
            </Typography>
          </Box>
        ))}
      </FormGroup>
    </Box>
  );
}

const UNIT_AT_END = /\s*\(([^()]+)\)\s*$/;

/** A label that ends in its unit, "Longest run (seconds)", as the name and the unit. */
export function splitUnit(label: string): { readonly name: string; readonly unit: string | undefined } {
  const match = UNIT_AT_END.exec(label);
  if (match === null || match.index === 0) return { name: label, unit: undefined };
  return { name: label.slice(0, match.index), unit: match[1] };
}

export function NumberField({ field, value, disabled, onChange }: ChoiceProps) {
  const { name, unit } = splitUnit(fieldLabel(field));
  return (
    <TextField
      size="small"
      type="number"
      label={name}
      helperText={field.description}
      value={typeof value === 'number' ? String(value) : ''}
      disabled={disabled}
      onChange={(event) => {
        const text = event.target.value;
        // An empty box is `null`, never `0`. `Number('')` is 0, and a budget or
        // a project id silently becoming zero is a value a form must not invent.
        onChange(field.key, text === '' ? null : Number(text));
      }}
      slotProps={
        unit === undefined ? undefined : { input: { endAdornment: <InputAdornment position="end">{unit}</InputAdornment> } }
      }
      sx={{ maxWidth: unit === undefined ? '10rem' : '14rem' }}
    />
  );
}
