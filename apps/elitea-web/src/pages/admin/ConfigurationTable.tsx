/**
 * Fields that form a grid, shown as one small table (issue 4788): the
 * circuit breaker's rules by risk tier. A field names its table, its row and
 * its column (`table`); the rows and columns come in the order the server
 * lists them, and each cell is the field's own number box or choice.
 */
import { useId } from 'react';

import Box from '@mui/material/Box';
import TextField from '@mui/material/TextField';
import MenuItem from '@mui/material/MenuItem';
import Typography from '@mui/material/Typography';

import type { GridTableColumn } from '@/shared/ui/grid-table';

import { AdminTable } from './AdminTable';
import { choiceLabel } from './ConfigurationChoiceFields';
import type { AdminConfigField } from './api/adminConfigurationApi';

interface TableProps {
  readonly fields: readonly AdminConfigField[];
  readonly values: Readonly<Record<string, unknown>>;
  readonly disabled: boolean;
  readonly onChange: (key: string, next: unknown) => void;
}

/** The distinct names, in the order they first appear. */
function distinct(names: readonly string[]): readonly string[] {
  return [...new Set(names)];
}

function Cell({ field, value, disabled, onChange, label, describedBy }: Omit<TableProps, 'fields' | 'values'> & {
  readonly field: AdminConfigField;
  readonly describedBy: string | undefined;
  readonly value: unknown;
  readonly label: string;
}) {
  if (field.enum !== undefined && field.enum.length > 0) {
    return (
      <TextField
        select
        size="small"
        value={typeof value === 'string' ? value : ''}
        disabled={disabled}
        slotProps={{ htmlInput: { 'aria-label': label, 'aria-describedby': describedBy } }}
        onChange={(event) => {
          onChange(field.key, event.target.value);
        }}
        sx={{ minWidth: '8rem' }}
      >
        {field.enum.map((option) => (
          <MenuItem key={option} value={option}>
            {choiceLabel(field, option)}
          </MenuItem>
        ))}
      </TextField>
    );
  }
  return (
    <TextField
      size="small"
      type="number"
      value={typeof value === 'number' ? String(value) : ''}
      disabled={disabled}
      slotProps={{ htmlInput: { 'aria-label': label, 'aria-describedby': describedBy } }}
      onChange={(event) => {
        onChange(field.key, event.target.value === '' ? null : Number(event.target.value));
      }}
      sx={{ width: '6rem' }}
    />
  );
}

interface Rule {
  readonly name: string;
  readonly help: string | undefined;
  readonly id: string;
}

export function ConfigurationTable({ fields, values, disabled, onChange }: TableProps) {
  const cells = fields.flatMap((field) => (field.table === undefined ? [] : [{ field, ...field.table }]));
  const idBase = useId();
  const rules: readonly Rule[] = distinct(cells.map((cell) => cell.row)).map((name, index) => ({
    name,
    help: cells.find((cell) => cell.row === name)?.help,
    id: `${idBase}-row${index}`,
  }));
  const columns: GridTableColumn<Rule>[] = [
    {
      field: 'rule',
      label: '',
      width: 'minmax(12rem, 2fr)',
      render: (rule) => (
        <Box>
          <Typography variant="bodyMedium" component="div">
            {rule.name}
          </Typography>
          {rule.help === undefined ? null : (
            <Typography id={rule.id} variant="bodySmall" color="text.secondary" component="div">
              {rule.help}
            </Typography>
          )}
        </Box>
      ),
    },
    ...distinct(cells.map((cell) => cell.column)).map(
      (column): GridTableColumn<Rule> => ({
        field: column,
        label: column,
        width: 'minmax(7rem, 1fr)',
        render: (rule) => {
          const cell = cells.find((entry) => entry.row === rule.name && entry.column === column);
          return cell === undefined ? null : (
            <Cell
              field={cell.field}
              value={values[cell.field.key]}
              disabled={disabled}
              onChange={onChange}
              label={`${rule.name} — ${column}`}
              describedBy={rule.help === undefined ? undefined : rule.id}
            />
          );
        },
      }),
    ),
  ];
  return (
    <AdminTable
      columns={columns}
      rows={rules}
      getRowKey={(rule) => rule.id}
      label={cells[0]?.name ?? ''}
    />
  );
}
