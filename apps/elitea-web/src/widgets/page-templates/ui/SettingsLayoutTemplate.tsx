import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';
import { SETTINGS_LAYOUT } from '@/shared/ui/settings/settings.constants';
import { SettingsDrawer, type SettingsSection } from '@/shared/ui/settings/SettingsDrawer';

export interface SettingsLayoutTemplateProps {
  /** The rows of the settings menu, by group. The row of the current address is marked. */
  readonly sections: SettingsSection[];
  readonly onItemClick: (tabId: string) => void;
  /** `native`: Settings in the dialog of the desktop app. */
  readonly variant?: 'web' | 'native';
  /** The section on screen: a `SettingsPageTemplate`, or the router's outlet. */
  readonly children: ReactNode;
}

/**
 * The settings frame (ADR-0062 stage 3): the menu, and the open section beside
 * it. It is the layout of `routes/_shell/settings/settings-layout.tsx` without
 * its routing and permissions. It is apart from `SettingsPageTemplate`, because
 * the menu and the sections are nested routes: the menu stays while a section
 * changes. No screen uses it yet: screens move in stage 5.
 */
export function SettingsLayoutTemplate({
  sections,
  onItemClick,
  variant = 'web',
  children,
}: SettingsLayoutTemplateProps): ReactNode {
  return (
    <Box sx={frameSx}>
      <Box sx={variant === 'native' ? nativeMenuSx : menuSx}>
        <SettingsDrawer sections={sections} onItemClick={onItemClick} variant={variant} />
      </Box>
      <Box component="section" aria-label={t('shared.ui.settings.drawer.title', 'Settings')} sx={sectionSx}>
        {children}
      </Box>
    </Box>
  );
}

const frameSx: SxProps<Theme> = { display: 'flex', height: '100%' };

// `SettingsDrawer` draws the menu's fill and the rule at its edge, so the frame gives it only its place.
const nativeMenuSx: SxProps<Theme> = { flexShrink: 0, height: '100%' };

const menuSx: SxProps<Theme> = { ...nativeMenuSx, width: SETTINGS_LAYOUT.DRAWER_WIDTH };

const sectionSx: SxProps<Theme> = (theme: Theme) => ({
  flexGrow: 1,
  minWidth: 0,
  height: '100%',
  overflow: 'auto',
  background: theme.vars.palette.background.settingsPage,
});
