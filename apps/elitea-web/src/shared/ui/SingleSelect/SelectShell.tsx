import type { ReactNode } from 'react';
import { useId } from 'react';

// [S1-D] Interim icon, same class of gap BaseModal.tsx documents for
// `CloseIcon`: the baseline's `ArrowDownIcon` (`@/components/Icons/
// ArrowDownIcon`) is not part of S2's ported `shared/ui/icons/` set (its
// 16x16 chevron path is not among the ported SVGs — verified: no icon file
// in `shared/ui/icons/svg/` matches that path data). `ExpandMore` is the
// standard @mui/icons-material chevron used as `Select`'s `IconComponent`
// (R-I1-compliant single-icon import).
// TODO(S2 follow-up): swap for `@/shared/ui/icons/arrow-down-icon` once it lands.
import ExpandMoreIcon from '@mui/icons-material/ExpandMore';
import FormControl from '@mui/material/FormControl';
import FormHelperText from '@mui/material/FormHelperText';
import InputLabel from '@mui/material/InputLabel';
import MenuItem from '@mui/material/MenuItem';
import Select, { type SelectChangeEvent } from '@mui/material/Select';
import type { SxProps, Theme } from '@mui/material/styles';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import { combineSx } from '../lib/combineSx';
import { SingleSelectDropdown } from '../SingleSelectDropdown';
import type { SingleSelectOption } from '../SingleSelectMenuItem';

/** @public What `SingleSelect` and `MultiSelect` take in `field`: the form of the field and what stands around it. */
export type SelectFieldOptions = {
  /** Under the field. The text of an error takes its place. */
  helperText?: ReactNode;
  /** The test id, on the native input that holds the value. */
  testId?: string;
  /** The accessible name of a field with no `label`. */
  ariaLabel?: string;
} & (
  | {
      /** The field that screens draw with a MUI `TextField` and `select`: a border with the label in it. */
      shape: 'framed';
      size?: 'small' | 'medium';
      fullWidth?: boolean;
      margin?: 'none' | 'dense' | 'normal';
    }
  /** The field with an underline is small and takes the full width. */
  | { shape?: undefined; size?: never; fullWidth?: never; margin?: never }
);

interface SelectShellProps<Value extends string | string[]> {
  readonly field: SelectFieldOptions | undefined;
  readonly frame: {
    readonly id?: string | undefined;
    readonly label: string | undefined;
    readonly placeholder: string | undefined;
    readonly disabled: boolean | undefined;
    readonly required?: boolean | undefined;
    readonly error: string | undefined;
    readonly sx: SxProps<Theme> | undefined;
  };
  readonly select: {
    readonly value: Value;
    readonly onChange: (value: Value) => void;
    /** Draws the closed field: a string, or a node of the caller. */
    readonly renderValue: (value: Value) => ReactNode;
    readonly multiple?: boolean;
    readonly onOpen?: (() => void) | undefined;
    readonly onClose?: (() => void) | undefined;
  };
  /** The rows of the list. MUI reads them as direct children, so this is an array and never a component. */
  readonly children: ReactNode;
}

/** Autofill writes the native input, and MUI hands over its text also when the list has several values. */
function chosen<Value extends string | string[]>(value: unknown, multiple: boolean | undefined): Value {
  return (multiple && typeof value === 'string' ? value.split(',') : value) as Value;
}

/** The closed field around the list of `SingleSelect` and `MultiSelect`, in its two forms. Only these two use it. */
export function SelectShell<Value extends string | string[]>(props: SelectShellProps<Value>): ReactNode {
  return props.field?.shape === 'framed' ? <FramedSelect {...props} /> : <UnderlinedSelect {...props} />;
}

function selectName({ field, frame }: Pick<SelectShellProps<string>, 'field' | 'frame'>): string | undefined {
  if (field?.ariaLabel !== undefined) return field.ariaLabel;
  return frame.label ? undefined : (frame.placeholder ?? t('shared.ui.singleSelect.ariaLabel', 'Select an option'));
}

/**
 * The MUI `TextField` itself, so the arrow, the label in the border and its move are those of the fields next to it.
 * With a `placeholder` the field shows it while nothing is chosen, and the label stays up to make room.
 */
function FramedSelect<Value extends string | string[]>({
  field,
  frame,
  select: { value, onChange, ...select },
  children,
}: SelectShellProps<Value>): ReactNode {
  const { id, label, placeholder, disabled, required, error, sx } = frame;
  const showsEmpty = placeholder !== undefined;
  return (
    <TextField
      select
      variant="outlined"
      id={id}
      label={label}
      value={value}
      disabled={disabled}
      required={required}
      error={Boolean(error)}
      helperText={error || field?.helperText}
      size={field?.size}
      fullWidth={field?.fullWidth}
      margin={field?.margin}
      sx={sx}
      onChange={(event) => onChange(chosen<Value>(event.target.value, select.multiple))}
      slotProps={{
        select: { ...select, displayEmpty: showsEmpty, renderValue: (selected) => select.renderValue(selected as Value) },
        inputLabel: showsEmpty ? { shrink: true } : {},
        htmlInput: { 'data-testid': field?.testId, 'aria-label': selectName({ field, frame }) },
      }}
    >
      {children}
    </TextField>
  );
}

function UnderlinedSelect<Value extends string | string[]>({
  field,
  frame,
  select: { value, onChange, ...select },
  children,
}: SelectShellProps<Value>): ReactNode {
  const { id, label, disabled, required, error, sx } = frame;
  const generatedId = useId();
  const selectId = id ?? `single-select-${generatedId}`;
  const labelId = `${selectId}-label`;
  const helperId = `${selectId}-helper-text`;
  const helperText = error || field?.helperText;

  return (
    <FormControl
      fullWidth
      required={required}
      error={Boolean(error)}
      disabled={disabled}
      size="small"
      variant="standard"
      sx={combineSx(formControlSx, sx)}
    >
      {label && (
        <InputLabel
          id={labelId}
          shrink
        >
          {label}
        </InputLabel>
      )}
      <Select<Value>
        {...select}
        variant="standard"
        labelId={label ? labelId : undefined}
        id={selectId}
        value={value}
        label={label}
        displayEmpty
        aria-label={selectName({ field, frame })}
        aria-describedby={helperText ? helperId : undefined}
        inputProps={{ 'data-testid': field?.testId }}
        onChange={(event: SelectChangeEvent<Value>) => onChange(chosen<Value>(event.target.value, select.multiple))}
        IconComponent={ExpandMoreIcon}
      >
        {children}
      </Select>
      {helperText && <FormHelperText id={helperId}>{helperText}</FormHelperText>}
    </FormControl>
  );
}

/** What the closed field shows while no option is chosen. */
export function emptyValue(field: SelectFieldOptions | undefined, placeholder: string | undefined): ReactNode {
  if (field?.shape === 'framed') {
    return (
      <Typography
        variant="inherit"
        component="span"
        sx={(theme: Theme) => ({ color: theme.vars.palette.role.textMuted })}
      >
        {placeholder}
      </Typography>
    );
  }
  return (
    <Typography
      variant="labelMedium"
      color="text.secondary"
      component="em"
    >
      {placeholder ?? t('shared.ui.singleSelect.placeholder', 'None')}
    </Typography>
  );
}

/** The rows of the list, or one row that says there are none. */
export function optionRows(
  options: readonly SingleSelectOption[],
  isSelected: (value: string) => boolean,
  onClear?: () => void,
): ReactNode {
  if (options.length === 0) {
    return (
      <MenuItem
        value=""
        disabled
      >
        {t('shared.ui.singleSelect.empty', 'No options')}
      </MenuItem>
    );
  }
  return options.map((option) => (
    <SingleSelectDropdown
      key={option.value}
      value={option.value}
      option={option}
      isSelected={isSelected(option.value)}
      {...(onClear ? { onClear } : {})}
    />
  ));
}

const formControlSx: SxProps<Theme> = {
  minWidth: '10rem',
};
