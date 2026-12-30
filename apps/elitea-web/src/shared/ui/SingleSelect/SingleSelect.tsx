import type { ReactNode } from 'react';
import { useCallback, useMemo } from 'react';

import MenuItem from '@mui/material/MenuItem';
import type { SxProps, Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import type { SingleSelectOption } from '../SingleSelectMenuItem';
import { emptyValue, optionRows, SelectShell, type SelectFieldOptions } from './SelectShell';

/**
 * @public
 *
 * `error` doubles as the error flag: a non-empty string switches the field
 * into its error state AND supplies the helper text shown below it.
 */
export interface SingleSelectProps {
  value: string;
  onChange: (value: string) => void;
  options: SingleSelectOption[];
  label?: string;
  /**
   * Shown in place of the value when it matches no option (e.g. the initial `''`). A framed field with no placeholder
   * is empty then, with its label inside; with one it also shows the option whose value is `''` («All providers»).
   */
  placeholder?: string;
  disabled?: boolean;
  required?: boolean;
  error?: string;
  /** Clicking the already-selected option calls this instead of a no-op reselect. */
  onClear?: () => void;
  id?: string;
  sx?: SxProps<Theme>;
  /** The form of the field, its helper text and its test id. */
  field?: SelectFieldOptions;
}

/**
 * A single-value select built on MUI's `Select`/`FormControl`/`InputLabel`,
 * styled entirely through `shared/brand/mui-overrides/{MuiSelect,MuiMenu,
 * MuiList,MuiMenuItem}.ts` (R-T12, already wired) plus this file's own
 * layout `sx`.
 *
 * Ported from `apps/elitea-ui/src/[fsd]/shared/ui/select/SingleSelect.jsx`,
 * substantially trimmed. The baseline is a 50-prop component covering
 * multi-select with removable chips, grouped options with sticky headers,
 * an inline search bar, a "flat menu action" row, a remote-search loading
 * footer, and per-option avatars/custom renderers — each of those either
 * needs an app-level constant this layer-bottom `shared/ui` component
 * cannot import (`FLAT_MENU_ACTION_VALUE` from `@/[fsd]/shared/lib/
 * constants`) or a sibling `shared/ui` component this unit's scope does not
 * include (`SimpleSearchBar`, `InfoTooltip`, `Banner`). This component has
 * one value, and `MultiSelect` has several: one committed `value`, one `onChange`, an
 * optional `onClear` for "click the selected row again to clear" (the one
 * baseline interaction distinctive enough to be worth preserving on its
 * own). The 12-prop budget (§3.5) would also have forced grouping most of
 * the dropped surface into option objects even if it were in scope.
 *
 * The field has an underline by default. `field={{ shape: 'framed' }}` draws
 * the MUI outlined field that most screens use (`SelectShell`).
 */
export function SingleSelect({
  value,
  onChange,
  options,
  label,
  placeholder,
  disabled,
  required,
  error,
  onClear,
  id,
  sx,
  field,
}: SingleSelectProps): ReactNode {
  const hasMatch = useMemo(() => options.some((option) => option.value === value), [options, value]);
  const framed = field?.shape === 'framed';

  const renderValue = useCallback(
    (selected: string) => {
      const found = options.find((option) => option.value === selected);
      if (!found) return emptyValue(field, placeholder);
      if (framed) return found.label;
      return (
        <Typography
          variant="labelMedium"
          color="inherit"
        >
          {found.label}
        </Typography>
      );
    },
    [options, placeholder, field, framed],
  );

  return (
    <SelectShell
      field={field}
      frame={{ id, label, placeholder, disabled, required, error, sx }}
      select={{ value, onChange, renderValue }}
    >
      {!hasMatch && (
        <MenuItem
          value=""
          sx={hiddenSx}
        />
      )}
      {optionRows(options, (option) => option === value, onClear)}
    </SelectShell>
  );
}

const hiddenSx: SxProps<Theme> = {
  display: 'none',
};
