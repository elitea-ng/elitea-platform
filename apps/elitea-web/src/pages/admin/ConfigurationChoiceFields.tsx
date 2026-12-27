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
  const reasonId = (option: string): string => `${idBase}-${option}`;
  const gone = leftOver(field, value);
  return (
    <Box component="fieldset" sx={{ border: 0, padding: 0, margin: 0, minWidth: 0, display: 'flex', flexDirection: 'column', gap: '0.375rem' }}>
      <Typography variant="headingSmall" component="legend" sx={{ padding: 0 }}>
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
          return (
            <FormControlLabel
              key={option}
              sx={rowSx}
              control={
                <BaseCheckbox
                  size="small"
                  sx={boxSx}
                  checked={held.has(option) || reason !== undefined}
                  disabled={disabled || reason !== undefined}
                  slotProps={reason === undefined ? undefined : { input: { 'aria-describedby': reasonId(option) } }}
                  onChange={(event) => {
                    onChange(field.key, chosenOptions(field, value, option, event.target.checked));
                  }}
                />
              }
              label={choiceLabel(field, option)}
            />
          );
        })}
        {gone.map((entry) => (
          <FormControlLabel
            key={entry}
            sx={rowSx}
            control={
              <BaseCheckbox
                size="small"
                sx={boxSx}
                checked
                disabled={disabled}
                slotProps={{ input: { 'aria-describedby': reasonId(`gone-${entry}`) } }}
                onChange={(event) => {
                  onChange(field.key, chosenOptions(field, value, entry, event.target.checked));
                }}
              />
            }
            label={entry}
          />
        ))}
      </FormGroup>
      {Object.entries(locked).map(([option, reason]) => (
        <Typography key={option} id={reasonId(option)} variant="bodySmall" color="text.secondary" component="div">
          {reason}
        </Typography>
      ))}
      {gone.map((entry) => (
        <Typography key={entry} id={reasonId(`gone-${entry}`)} variant="bodySmall" color="text.secondary" component="div">
          {entry}: {t('pages.admin.configuration.choice.notOffered', 'Not offered any more')}
        </Typography>
      ))}
    </Box>
  );
}

/** One left edge for the title, the boxes and the text: no outdent, no padding in front of a box. */
const rowSx = { marginLeft: 0, marginRight: 0 } as const;
const boxSx = { paddingLeft: 0 } as const;

const UNIT_AT_END = /\s*\(([^()]+)\)\s*$/;

/** A label that ends in its unit, "Longest run (seconds)", as the name and the unit. */
export function splitUnit(label: string): { readonly name: string; readonly unit: string | undefined } {
  const match = UNIT_AT_END.exec(label);
  if (match === null || match.index === 0) return { name: label, unit: undefined };
  return { name: label.slice(0, match.index), unit: match[1] };
}

export function NumberField({ field, value, disabled, onChange }: ChoiceProps) {
  const { name, unit } = splitUnit(fieldLabel(field));
  const helpId = useId();
  const help = field.description === undefined || field.description === '' ? undefined : field.description;
  // The box stays as wide as its digits; the help takes the width of the text around it.
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: '0.375rem', minWidth: 0 }}>
      <TextField
        size="small"
        type="number"
        label={name}
        value={typeof value === 'number' ? String(value) : ''}
        disabled={disabled}
        onChange={(event) => {
          const text = event.target.value;
          // An empty box is `null`, never `0`. `Number('')` is 0, and a budget or
          // a project id silently becoming zero is a value a form must not invent.
          onChange(field.key, text === '' ? null : Number(text));
        }}
        slotProps={{
          htmlInput: { 'aria-describedby': help === undefined ? undefined : helpId },
          ...(unit === undefined ? {} : { input: { endAdornment: <InputAdornment position="end">{unit}</InputAdornment> } }),
        }}
        sx={{ width: unit === undefined ? '10rem' : '14rem', maxWidth: '100%' }}
      />
      {help === undefined ? null : (
        <Typography id={helpId} variant="bodySmall" color="text.secondary" component="div">
          {help}
        </Typography>
      )}
    </Box>
  );
}
