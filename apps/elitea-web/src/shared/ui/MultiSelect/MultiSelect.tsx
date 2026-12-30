import type { ReactNode, SyntheticEvent } from 'react';

import Box from '@mui/material/Box';
import Chip from '@mui/material/Chip';
import type { SxProps, Theme } from '@mui/material/styles';

import type { SelectFieldOptions, SingleSelectOption } from '../SingleSelect';
import { emptyValue, optionRows, SelectShell } from '../SingleSelect/SelectShell';

/** @public */
export interface MultiSelectProps {
  value: readonly string[];
  /** Gets the whole new choice, after each click on a row and after a chip is removed. */
  onChange: (value: string[]) => void;
  options: readonly SingleSelectOption[];
  label?: string;
  /** Shown while nothing is chosen. A framed field with no placeholder is empty then, with its label inside. */
  placeholder?: string;
  disabled?: boolean;
  /** A text here marks the field as wrong and takes the place of the helper text. */
  error?: string;
  /** `chips` (default): one chip for each value, with a button that removes it. `text`: the labels in one line. */
  display?: 'chips' | 'text';
  /** The form of the field, its helper text and its test id. */
  field?: SelectFieldOptions;
  onOpen?: () => void;
  /** The list closes: the moment to save a choice that must go out once. */
  onClose?: () => void;
  sx?: SxProps<Theme>;
}

/** Removing a chip takes the focused element away, so the focus goes to the field first and stays on the page. */
function focusField(event: SyntheticEvent): void {
  event.currentTarget.closest<HTMLElement>('[role="combobox"]')?.focus();
}

/**
 * A choice of several values from a list (ADR-0062, Amendment 5, item 3). The field and the rows are those of
 * `SingleSelect`: a chosen row has the check mark, and the list stays open while a person chooses. A value that no
 * option has is shown as itself, so it can be seen and its chip removed.
 */
export function MultiSelect({
  value,
  onChange,
  options,
  label,
  placeholder,
  disabled,
  error,
  display = 'chips',
  field,
  onOpen,
  onClose,
  sx,
}: MultiSelectProps): ReactNode {
  const labelOf = (item: string): string => options.find((option) => option.value === item)?.label ?? item;

  const renderValue = (all: string[]): ReactNode => {
    const selected = [...new Set(all)];
    if (selected.length === 0) return emptyValue(field, placeholder);
    if (display === 'text') return selected.map(labelOf).join(', ');
    return (
      <Box sx={chipsSx}>
        {selected.map((item) => (
          <Chip
            key={item}
            size="small"
            label={labelOf(item)}
            // The field opens its list on a press; a press on a chip is for the chip.
            onMouseDown={(event) => event.stopPropagation()}
            // So does a key: Enter or Space on a chip would open the list.
            onKeyDown={(event) => event.stopPropagation()}
            {...(disabled
              ? {}
              : {
                  onDelete: (event: SyntheticEvent) => {
                    focusField(event);
                    onChange(value.filter((other) => other !== item));
                  },
                })}
          />
        ))}
      </Box>
    );
  };

  return (
    <SelectShell<string[]>
      field={field}
      frame={{ label, placeholder, disabled, error, sx }}
      select={{ value: [...value], onChange, renderValue, multiple: true, onOpen: () => onOpen?.(), onClose: () => onClose?.() }}
    >
      {optionRows(options, (option) => value.includes(option))}
    </SelectShell>
  );
}

const chipsSx: SxProps<Theme> = { display: 'flex', flexWrap: 'wrap', gap: 0.5 };
