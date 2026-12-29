import useMediaQuery from '@mui/material/useMediaQuery';
import Box from '@mui/material/Box';
import type { SxProps, Theme } from '@mui/material/styles';

import { type SettingsSection, SettingsDrawer } from '@/shared/ui/settings/SettingsDrawer';
import { SettingsNarrowNav } from '@/shared/ui/settings/SettingsNarrowNav';
import { SETTINGS_LAYOUT } from '@/shared/ui/settings/settings.constants';

export interface SettingsMenuProps {
  readonly sections: SettingsSection[];
  /** The label of the open row, for the narrow menu's button. */
  readonly currentLabel: string;
  readonly onItemClick: (tabId: string) => void;
  /** The desktop app's dialog: its own drawer look, never the narrow button. */
  readonly native: boolean;
}

/**
 * The Settings menu: a column beside the page, or in a narrow window one button
 * above it that unfolds the same menu (`SettingsNarrowNav`).
 */
export function SettingsMenu({ sections, currentLabel, onItemClick, native }: SettingsMenuProps) {
  const narrow = useMediaQuery((theme: Theme) => theme.breakpoints.down('md')) && !native;
  if (narrow) return <SettingsNarrowNav sections={sections} currentLabel={currentLabel} onItemClick={onItemClick} />;
  return (
    <Box sx={native ? nativeDrawerSx : drawerSx}>
      <SettingsDrawer sections={sections} onItemClick={onItemClick} variant={native ? 'native' : 'web'} />
    </Box>
  );
}

const drawerSx: SxProps<Theme> = (theme) => ({
  width: SETTINGS_LAYOUT.DRAWER_WIDTH,
  flexShrink: 0,
  height: '100%',
  backgroundColor: theme.vars.palette.background.secondary,
  borderRight: `0.0625rem solid ${theme.vars.palette.border.table ?? 'transparent'}`,
  boxSizing: 'border-box',
});

const nativeDrawerSx: SxProps<Theme> = { flexShrink: 0, height: '100%' };
