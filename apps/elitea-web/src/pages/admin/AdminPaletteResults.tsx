/**
 * The palette's result list (issues 4202 and 4615): the listbox of the
 * combobox (`./useAdminPaletteCombobox`). MUI's hook gives the list, every
 * option and the highlight their roles and ARIA state; the highlighted option
 * carries the class `Mui-focused`, and the field names it as its active descendant.
 * Groups are headed lists, as in MUI's own Autocomplete.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { SxProps, Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { paletteRowDetail, paletteRowTitle, type PaletteSection } from './adminPaletteRows';
import type { PaletteCombobox } from './useAdminPaletteCombobox';
import { paletteRowKey } from './useAdminPalette';

export interface AdminPaletteResultsProps {
  readonly combobox: PaletteCombobox;
  readonly sections: readonly PaletteSection[];
  readonly label: string;
}

const listSx: SxProps<Theme> = { maxHeight: '60vh', overflowY: 'auto', margin: 0, padding: 0, listStyle: 'none' };
const innerSx: SxProps<Theme> = { margin: 0, padding: 0, listStyle: 'none' };
const groupSx: SxProps<Theme> = { color: 'role.textMuted', paddingX: 1, paddingTop: 1 };

const optionSx = (theme: Theme) => ({
  display: 'flex',
  flexDirection: 'column',
  alignItems: 'flex-start',
  width: '100%',
  paddingX: 1,
  paddingY: 0.5,
  borderRadius: theme.vars.shape.radiusSm,
  cursor: 'pointer',
  color: theme.vars.palette.role.text,
  '&:hover, &.Mui-focused': { backgroundColor: theme.vars.palette.role.selected },
});

export function AdminPaletteResults({ combobox, sections, label }: AdminPaletteResultsProps): ReactNode {
  const { groupedOptions, getListboxProps, getOptionProps } = combobox;
  const labels = new Map(sections.map((section) => [section.id, section.label] as const));
  return (
    <Box component="ul" {...getListboxProps()} aria-labelledby={undefined} aria-label={label} data-testid="admin-palette-results" sx={listSx}>
      {groupedOptions.map((group) => (
        <Box component="li" key={group.key} data-testid={`admin-palette-group-${group.group}`}>
          <Typography variant="labelMedium" sx={groupSx}>
            {labels.get(group.group)}
          </Typography>
          <Box component="ul" sx={innerSx}>
            {group.options.map((row, offset) => {
              const { key, ...props } = getOptionProps({ option: row, index: group.index + offset });
              const detail = paletteRowDetail(row);
              return (
                <Box component="li" key={key} {...props} data-testid={`admin-palette-option-${paletteRowKey(row)}`} sx={optionSx}>
                  <Typography variant="bodyMedium" noWrap>
                    {paletteRowTitle(row)}
                  </Typography>
                  {detail === undefined ? null : (
                    <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} noWrap>
                      {detail}
                    </Typography>
                  )}
                </Box>
              );
            })}
          </Box>
        </Box>
      ))}
    </Box>
  );
}
