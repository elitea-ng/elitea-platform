import { useCallback, useId, useState } from 'react';

import ExpandMoreIcon from '@mui/icons-material/ExpandMore';
import Box from '@mui/material/Box';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';
import { typeScale } from '@/shared/brand/typeScale';

import { SettingsDrawer, type SettingsSection } from './SettingsDrawer';

export interface SettingsNarrowNavProps {
  readonly sections: SettingsSection[];
  /** The label of the open row, shown on the button; empty when none is open. */
  readonly currentLabel: string;
  readonly onItemClick: (tabId: string) => void;
}

/**
 * The Settings menu in a narrow window: one button above the page that names
 * the open row and unfolds the whole menu (same groups, headings and rows as
 * the side drawer). Choosing a row folds it again. The button is a disclosure:
 * `aria-expanded` and `aria-controls`, reachable with Tab, opened with Enter or
 * Space.
 */
export function SettingsNarrowNav({ sections, currentLabel, onItemClick }: SettingsNarrowNavProps) {
  const [open, setOpen] = useState(false);
  const panelId = useId();
  const toggle = useCallback(() => setOpen((value) => !value), []);
  const choose = useCallback(
    (tabId: string) => {
      setOpen(false);
      onItemClick(tabId);
    },
    [onItemClick],
  );
  const title = t('shared.ui.settings.drawer.title', 'Settings');

  return (
    <Box sx={rootSx}>
      <Box component="button" type="button" aria-expanded={open} aria-controls={panelId} onClick={toggle} sx={buttonSx}>
        <Box component="span">{currentLabel === '' ? title : `${title}: ${currentLabel}`}</Box>
        <ExpandMoreIcon sx={open ? openChevronSx : chevronSx} />
      </Box>
      <Box id={panelId} hidden={!open} sx={panelSx}>
        {open ? <SettingsDrawer sections={sections} onItemClick={choose} layout="stacked" /> : null}
      </Box>
    </Box>
  );
}

// An unfolded menu is taller than a short window: it scrolls inside, and the page below keeps its room.
const panelSx: SxProps<Theme> = (theme) => ({
  maxHeight: '50vh',
  overflowY: 'auto',
  // The edge says where the menu ends and the page begins.
  borderBottom: `0.0625rem solid ${theme.vars.palette.border.table ?? 'transparent'}`,
  boxShadow: `0 0.5rem 0.5rem -0.5rem ${theme.vars.palette.border.table ?? 'transparent'}`,
});

const rootSx: SxProps<Theme> = { flexShrink: 0, width: '100%' };

const buttonSx: SxProps<Theme> = (theme) => ({
  width: '100%',
  minHeight: '2.75rem',
  display: 'flex',
  alignItems: 'center',
  justifyContent: 'space-between',
  paddingBlock: 0,
  paddingInline: theme.spacing(2),
  boxSizing: 'border-box',
  border: 'none',
  borderBottom: `0.0625rem solid ${theme.vars.palette.border.table ?? 'transparent'}`,
  font: 'inherit',
  ...typeScale(theme.typography.labelSmall),
  color: theme.vars.palette.role.textMuted,
  backgroundColor: theme.vars.palette.background.tabPanel,
  cursor: 'pointer',
});

const chevronSx: SxProps<Theme> = { transition: 'transform 0.2s ease-in-out' };
const openChevronSx: SxProps<Theme> = { transform: 'rotate(180deg)', transition: 'transform 0.2s ease-in-out' };
