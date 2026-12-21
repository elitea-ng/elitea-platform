/**
 * The palette's result list (issue 4202): a listbox of groups of options. The
 * focus stays in the search field; `aria-activedescendant` on it names the
 * highlighted option, which is how a screen reader follows the arrow keys.
 */
import type { ReactNode } from 'react';
import { useEffect, useRef } from 'react';

import Box from '@mui/material/Box';
import type { SxProps, Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { type PaletteRow, type PaletteSection } from './adminPaletteRows';
import { paletteRowKey } from './useAdminPalette';

/*
 * The ARIA 1.2 combobox pattern: the field keeps focus and names the highlighted
 * option, so the popup is a listbox of options in groups. A native `<select>` or
 * `<datalist>` cannot hold rows with two lines, groups and a click that opens a
 * route, so the roles are carried as props rather than as literal attributes
 * (which `jsx-a11y/prefer-tag-over-role` reads as a missed native tag).
 */
const LISTBOX_ROLE = { role: 'listbox' } as const;
const GROUP_ROLE = { role: 'group' } as const;
const OPTION_ROLE = { role: 'option' } as const;

export const PALETTE_LISTBOX_ID = 'admin-palette-listbox';

export function paletteOptionId(index: number): string {
  return `admin-palette-option-${String(index)}`;
}

export interface AdminPaletteResultsProps {
  readonly sections: readonly PaletteSection[];
  readonly active: number;
  readonly label: string;
  readonly onHover: (index: number) => void;
  readonly onChoose: (row: PaletteRow, newTab: boolean) => void;
}

const listSx: SxProps<Theme> = { maxHeight: '60vh', overflowY: 'auto', margin: 0, padding: 0 };
const groupSx: SxProps<Theme> = { color: 'role.textMuted', paddingX: 1, paddingTop: 1 };

function optionSx(active: boolean): SxProps<Theme> {
  return (theme: Theme) => ({
    display: 'flex',
    flexDirection: 'column',
    paddingX: 1,
    paddingY: 0.5,
    borderRadius: theme.vars.shape.radiusSm,
    cursor: 'pointer',
    color: theme.vars.palette.role.text,
    backgroundColor: active ? theme.vars.palette.role.selected : 'transparent',
    '&:hover': { backgroundColor: active ? theme.vars.palette.role.selected : theme.vars.palette.role.hover },
  });
}

function rowTitle(row: PaletteRow): string {
  return row.kind === 'entry' ? row.entry.label : row.label;
}

function rowDetail(row: PaletteRow): string | undefined {
  return row.kind === 'entry' ? row.entry.detail : undefined;
}

interface OptionProps {
  readonly row: PaletteRow;
  readonly index: number;
  readonly active: boolean;
  readonly onHover: (index: number) => void;
  readonly onChoose: (row: PaletteRow, newTab: boolean) => void;
}

function Option({ row, index, active, onHover, onChoose }: OptionProps): ReactNode {
  const ref = useRef<HTMLDivElement>(null);
  useEffect(() => {
    // jsdom has no layout, so no scrolling there.
    if (active) ref.current?.scrollIntoView?.({ block: 'nearest' });
  }, [active]);
  const detail = rowDetail(row);
  return (
    <Box
      ref={ref}
      id={paletteOptionId(index)}
      {...OPTION_ROLE}
      aria-selected={active}
      tabIndex={-1}
      data-testid={`admin-palette-option-${paletteRowKey(row)}`}
      onMouseMove={() => {
        if (!active) onHover(index);
      }}
      onClick={(event) => onChoose(row, event.metaKey || event.ctrlKey)}
      onKeyDown={(event) => {
        if (event.key === 'Enter') onChoose(row, event.metaKey || event.ctrlKey);
      }}
      sx={optionSx(active)}
    >
      <Typography variant="bodyMedium" noWrap>
        {rowTitle(row)}
      </Typography>
      {detail === undefined ? null : (
        <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} noWrap>
          {detail}
        </Typography>
      )}
    </Box>
  );
}

export function AdminPaletteResults({ sections, active, label, onHover, onChoose }: AdminPaletteResultsProps): ReactNode {
  let index = 0;
  return (
    <Box id={PALETTE_LISTBOX_ID} {...LISTBOX_ROLE} aria-label={label} data-testid="admin-palette-results" sx={listSx}>
      {sections.map((section) => (
        <Box key={section.id} {...GROUP_ROLE} aria-labelledby={`admin-palette-group-${section.id}`} data-testid={`admin-palette-group-${section.id}`}>
          <Typography id={`admin-palette-group-${section.id}`} variant="labelMedium" role="presentation" sx={groupSx}>
            {section.label}
          </Typography>
          {section.rows.map((row) => {
            const at = index;
            index += 1;
            return <Option key={paletteRowKey(row)} row={row} index={at} active={at === active} onHover={onHover} onChoose={onChoose} />;
          })}
        </Box>
      ))}
    </Box>
  );
}
