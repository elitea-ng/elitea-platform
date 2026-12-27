/**
 * Fields that form a grid, shown as one small table (issue 4788): the
 * circuit breaker's rules by risk tier. A field names its table, its row and
 * its column (`table`); the rows and columns come in the order the server
 * lists them, and each cell is the field's own number box or choice.
 */
import Table from '@mui/material/Table';
import TableBody from '@mui/material/TableBody';
import TableCell from '@mui/material/TableCell';
import TableHead from '@mui/material/TableHead';
import TableRow from '@mui/material/TableRow';
import TextField from '@mui/material/TextField';
import MenuItem from '@mui/material/MenuItem';
import Typography from '@mui/material/Typography';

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

function Cell({ field, value, disabled, onChange, label }: Omit<TableProps, 'fields' | 'values'> & {
  readonly field: AdminConfigField;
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
        slotProps={{ htmlInput: { 'aria-label': label } }}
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
      slotProps={{ htmlInput: { 'aria-label': label } }}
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
  const note = cells.find((cell) => cell.note !== undefined && cell.note !== '')?.note;
  return (
    <>
      {note === undefined ? null : (
        <Typography variant="bodySmall" color="text.secondary" component="div">
          {note}
        </Typography>
      )}
      <Table size="small" aria-label={cells[0]?.name ?? ''} sx={{ maxWidth: '45rem' }}>
        <TableHead>
          <TableRow>
            <TableCell />
            {columns.map((column) => (
              <TableCell key={column}>{column}</TableCell>
            ))}
          </TableRow>
        </TableHead>
        <TableBody>
          {rows.map((row) => (
            <TableRow key={row}>
              <TableCell component="th" scope="row">
                {row}
              </TableCell>
              {columns.map((column) => {
                const cell = cells.find((entry) => entry.row === row && entry.column === column);
                return (
                  <TableCell key={column}>
                    {cell === undefined ? null : (
                      <Cell
                        field={cell.field}
                        value={values[cell.field.key]}
                        disabled={disabled}
                        onChange={onChange}
                        label={`${row} — ${column}`}
                      />
                    )}
                  </TableCell>
                );
              })}
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </>
  );
}
