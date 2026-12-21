/**
 * The palette's result list (issue 4202): native lists of buttons, as the wiki
 * search's (`features/wiki-search/ui/SearchResults`): every row is reachable and
 * named without ARIA roles. The arrow keys move a highlight from the search
 * field (`aria-current` marks it); Tab is the palette's own group step.
 */
import type { ReactNode } from 'react';
import { useEffect, useRef } from 'react';

import Box from '@mui/material/Box';
import ButtonBase from '@mui/material/ButtonBase';
import type { SxProps, Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { type PaletteRow, type PaletteSection } from './adminPaletteRows';
import { paletteRowKey } from './useAdminPalette';

export interface AdminPaletteResultsProps {
  readonly sections: readonly PaletteSection[];
  readonly active: number;
  readonly label: string;
  readonly onHover: (index: number) => void;
  readonly onChoose: (row: PaletteRow, newTab: boolean) => void;
}

const listSx: SxProps<Theme> = { maxHeight: '60vh', overflowY: 'auto', margin: 0, padding: 0, listStyle: 'none' };
const innerSx: SxProps<Theme> = { margin: 0, padding: 0, listStyle: 'none' };
const groupSx: SxProps<Theme> = { color: 'role.textMuted', paddingX: 1, paddingTop: 1 };

function optionSx(active: boolean): SxProps<Theme> {
  return (theme: Theme) => ({
    display: 'flex',
    flexDirection: 'column',
    alignItems: 'flex-start',
    width: '100%',
    textAlign: 'start',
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
  const ref = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    // jsdom has no layout, so no scrolling there.
    if (active) ref.current?.scrollIntoView?.({ block: 'nearest' });
  }, [active]);
  const detail = rowDetail(row);
  return (
    <ButtonBase
      ref={ref}
      aria-current={active ? 'true' : undefined}
      data-testid={`admin-palette-option-${paletteRowKey(row)}`}
      onMouseMove={() => {
        if (!active) onHover(index);
      }}
      onClick={(event) => onChoose(row, event.metaKey || event.ctrlKey)}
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
    </ButtonBase>
  );
}

export function AdminPaletteResults({ sections, active, label, onHover, onChoose }: AdminPaletteResultsProps): ReactNode {
  let index = 0;
  return (
    <Box component="ul" aria-label={label} data-testid="admin-palette-results" sx={listSx}>
      {sections.map((section) => (
        <Box component="li" key={section.id} data-testid={`admin-palette-group-${section.id}`}>
          <Typography variant="labelMedium" sx={groupSx}>
            {section.label}
          </Typography>
          <Box component="ul" aria-label={section.label} sx={innerSx}>
          {section.rows.map((row) => {
            const at = index;
            index += 1;
            return (
              <li key={paletteRowKey(row)}>
                <Option row={row} index={at} active={at === active} onHover={onHover} onChoose={onChoose} />
              </li>
            );
          })}
          </Box>
        </Box>
      ))}
    </Box>
  );
}
