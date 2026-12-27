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

import { choiceLabel } from './ConfigurationChoiceFields';
import type { AdminConfigField } from './api/adminConfigurationApi';

const tableSx = { borderCollapse: 'collapse', maxWidth: '45rem', width: '100%' } as const;
const cellSx = { padding: '0.375rem 0.5rem', borderBottom: '1px solid', borderColor: 'role.border' } as const;
const headSx = { ...cellSx, textAlign: 'left', fontWeight: 600 } as const;
const rowHeadSx = { ...headSx, fontWeight: 400 } as const;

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

export function ConfigurationTable({ fields, values, disabled, onChange }: TableProps) {
  const cells = fields.flatMap((field) => (field.table === undefined ? [] : [{ field, ...field.table }]));
  const rows = distinct(cells.map((cell) => cell.row));
  const columns = distinct(cells.map((cell) => cell.column));
  const idBase = useId();
  const helpOf = (row: string): string | undefined => cells.find((cell) => cell.row === row)?.help;
  return (
    <>
      <Box component="table" aria-label={cells[0]?.name ?? ''} sx={tableSx}>
        <thead>
          <tr>
            <Box component="td" sx={cellSx} />
            {columns.map((column) => (
              <Box component="th" scope="col" key={column} sx={headSx}>
                {column}
              </Box>
            ))}
          </tr>
        </thead>
        <tbody>
          {rows.map((row, rowIndex) => (
            <tr key={row}>
              <Box component="th" scope="row" sx={rowHeadSx}>
                {row}
                {helpOf(row) === undefined ? null : (
                  <Typography id={`${idBase}-row${rowIndex}`} variant="bodySmall" color="text.secondary" component="div">
                    {helpOf(row)}
                  </Typography>
                )}
              </Box>
              {columns.map((column) => {
                const cell = cells.find((entry) => entry.row === row && entry.column === column);
                return (
                  <Box component="td" key={column} sx={cellSx}>
                    {cell === undefined ? null : (
                      <Cell
                        field={cell.field}
                        value={values[cell.field.key]}
                        disabled={disabled}
                        onChange={onChange}
                        label={`${row} — ${column}`}
                        describedBy={helpOf(row) === undefined ? undefined : `${idBase}-row${rowIndex}`}
                      />
                    )}
                  </Box>
                );
              })}
            </tr>
          ))}
        </tbody>
      </Box>
    </>
  );
}
