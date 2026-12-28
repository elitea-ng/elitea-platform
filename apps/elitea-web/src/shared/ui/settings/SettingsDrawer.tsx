import { memo, useCallback, useMemo } from 'react';

import { useLocation } from '@tanstack/react-router';

import DevicesOutlinedIcon from '@mui/icons-material/DevicesOutlined';
import GroupsOutlinedIcon from '@mui/icons-material/GroupsOutlined';
import MonitorHeartOutlinedIcon from '@mui/icons-material/MonitorHeartOutlined';
import BackupOutlinedIcon from '@mui/icons-material/BackupOutlined';
import ShieldOutlinedIcon from '@mui/icons-material/ShieldOutlined';

import Box from '@mui/material/Box';
import Divider from '@mui/material/Divider';
import SvgIcon from '@mui/material/SvgIcon';
import type { SxProps, Theme } from '@mui/material/styles';

import { AnalyticsIcon } from '../icons/analytics-icon';
import { BellIcon } from '../icons/bell-icon';
import { BriefcaseIcon } from '../icons/briefcase-icon';
import { CompassIcon } from '../icons/compass-icon';
import { ConfigurationIcon } from '../icons/configuration-icon';
import { DialIcon } from '../icons/dial-icon';
import { EnvironmentIcon } from '../icons/environment-icon';
import { HumanIcon } from '../icons/human-icon';
import { KeyIcon } from '../icons/key-icon';
import { LockIcon } from '../icons/lock-icon';
import { LogoutIcon } from '../icons/logout-icon';
import { MemoryIcon } from '../icons/memory-icon';
import { ModelIcon } from '../icons/model-icon';
import { PersonalizationIcon } from '../icons/personalization-icon';
import { PromptIcon } from '../icons/prompt-icon';
import { ReasonIcon } from '../icons/reason-icon';

import { SETTINGS_LAYOUT } from './settings.constants';
import {
  nativeDrawerSx,
  nativeHeaderSx,
  nativeHeaderTextSx,
  nativeIconSx,
  nativeItemSx,
  nativeItemTextSx,
  nativeMenuContainerSx,
  nativeSectionGroupSx,
  nativeSectionHeaderSx,
  sentenceCase,
} from './settingsDrawer.native';
import { t } from '@/shared/i18n';
import { typeScale } from '@/shared/brand/typeScale';

/** Tab definition used by `SettingsDrawer`. */
export interface SettingsTab {
  /** Unique identifier — matches the URL path segment. */
  id: string;
  /** Display label for the tab. */
  label: string;
  /** Optional icon reference — SettingsDrawer resolves icons internally via ICON_COMPONENTS. */
  icon?: React.ComponentType;
}

/** A group of tabs under a section header. */
export interface SettingsSection {
  /** Section label shown above its tabs. */
  section: string;
  /** Tabs in this section. */
  tabs: SettingsTab[];
}

export interface SettingsDrawerProps {
  /** Sections with their tabs. */
  sections: SettingsSection[];
  /** Called when a tab item is clicked. */
  onItemClick?: (tabId: string) => void;
  /**
   * `native`: the desktop app's sidebar look (its tint, compact rows, sentence-case
   * section names, no header bar), for Settings in a dialog over the app.
   */
  variant?: 'web' | 'native';
}

/*
 * ONE ENTRY PER TAB ID THAT `settings-layout.tsx` ACTUALLY RENDERS.
 *
 * This map used to be keyed on ids the layout no longer emits, so
 * `getIconComponent`'s `?? ConfigurationIcon` fallback answered for
 * `preferences`, `ai-personality`, `memory`, `usage` and `profile` — five of
 * the twelve nav rows drew the same generic gear. The baseline
 * (`[fsd]/features/settings/ui/settings-drawer/SettingsDrawer.jsx:26-42`)
 * gives each row its own glyph; these are that map, resolved against this
 * app's own icon set.
 */
const ICON_COMPONENTS: Record<string, React.ComponentType> = {
  'model-configuration': ModelIcon,
  prompts: PromptIcon,
  environment: EnvironmentIcon,
  tokens: KeyIcon,
  // The reference gives the briefcase to `project-general` and the compass to
  // `project-context` (`SettingsDrawer.jsx:30-31`). This app's slug for the
  // latter is `project-params`; the glyph follows the tab, not the slug.
  'project-general': BriefcaseIcon,
  'project-params': CompassIcon,
  secrets: LockIcon,
  users: HumanIcon,
  analytics: AnalyticsIcon,
  usage: DialIcon,
  profile: HumanIcon,
  personalization: PersonalizationIcon,
  preferences: PersonalizationIcon,
  'ai-personality': ReasonIcon,
  memory: MemoryIcon,
  notifications: BellIcon,
  devices: DevicesOutlinedIcon,
  // Issue 1617: the agent workforce (hiring and dismissal), not the generic
  // gear Webhooks above it falls back to; no other row uses it.
  'agent-workforce': GroupsOutlinedIcon,
  // ADR-0058 E5.11 (issue 2413): the project's security signals.
  security: ShieldOutlinedIcon,
  // ADR-0040 Amendment 1 (issue 4129): the watched agents and their scores.
  monitoring: MonitorHeartOutlinedIcon,
  // Issue 3920: back up and restore the project.
  backup: BackupOutlinedIcon,
  logout: LogoutIcon,
};

const getIconComponent = (tabId: string): React.ComponentType => {
  return ICON_COMPONENTS[tabId] ?? ConfigurationIcon;
};

const menuItemSx =
  (isActive: boolean): SxProps<Theme> =>
  (theme) => ({
    // The item renders as a real <button> (see the render below). The four
    // properties here reset the user-agent button styling. That styling
    // would otherwise override the ported look: a grey background, a
    // bevelled border, the browser's own font, and centred text.
    border: 'none',
    font: 'inherit',
    textAlign: 'left',
    width: 'calc(100% - 1.5rem)',
    padding: '0.5rem 0.75rem',
    margin: '0 0.75rem',
    gap: '0.5rem',
    display: 'flex',
    alignItems: 'center',
    maxWidth: 'calc(100% - 1.5rem)',
    height: '2rem',
    background: isActive
      ? theme.vars.palette.background.userInputBackgroundActive
      : theme.vars.palette.background.conversation.normal,
    // oxlint-disable-next-line elitea/ad-hoc-radius — ported from baseline
    borderRadius: '0.375rem',
    cursor: 'pointer',
    transition: 'all 0.2s ease-in-out',
    boxSizing: 'border-box',
    '&:hover': {
      backgroundColor: theme.vars.palette.background.conversation.hover,
    },
  });

const iconWrapperSx =
  (isActive: boolean): SxProps<Theme> =>
  (theme) => ({
    display: 'flex',
    alignItems: 'center',
    minWidth: '1rem',
    color: isActive ? theme.vars.palette.text.secondary : theme.vars.palette.icon.fill.stateButtonHover,
    '& svg': {
      fill: isActive ? theme.vars.palette.text.secondary : theme.vars.palette.icon.fill.stateButtonHover,
      width: '1rem',
      height: '1rem',
    },
  });

const menuItemTextSx =
  (isActive: boolean): SxProps<Theme> =>
  (theme) => ({
    ...typeScale(theme.typography.labelSmall),
    color: isActive ? theme.vars.palette.text.secondary : theme.vars.palette.text.metrics,
  });

/**
 * Left sidebar navigation for the Settings page. Ported from
 * `apps/elitea-ui/src/[fsd]/features/settings/ui/settings-drawer/SettingsDrawer.jsx`.
 */
export const SettingsDrawer = memo(function SettingsDrawer({ sections, onItemClick, variant = 'web' }: SettingsDrawerProps) {
  const native = variant === 'native';
  const location = useLocation();

  const isActiveTab = useCallback(
    (tabId: string) => {
      if (!tabId) return false;

      const pathSegments = location.pathname.split('/');
      const lastSegment = pathSegments[pathSegments.length - 1];

      if (
        tabId === 'model-configuration' &&
        (lastSegment === 'create-configuration' || pathSegments[pathSegments.length - 2] === 'create-configuration')
      ) {
        return true;
      }
      if (tabId === 'tokens' && lastSegment === 'create-personal-token') {
        return true;
      }
      return lastSegment === tabId;
    },
    [location.pathname],
  );

  const handleItemClick = useCallback(
    (tabId: string) => {
      onItemClick?.(tabId);
    },
    [onItemClick],
  );

  const renderedSections = useMemo(
    () =>
      sections.map((section, sectionIndex) => (
        <Box
          key={section.section}
          sx={native ? nativeSectionGroupSx : sectionGroupSx}
        >
          {sectionIndex > 0 && !native && <Divider sx={sectionDividerSx} />}
          <Box
            component="span"
            sx={native ? nativeSectionHeaderSx : sectionHeaderSx}
          >
            {native ? sentenceCase(section.section) : section.section}
          </Box>
          {section.tabs.map((tab) => {
            const IconComponent = getIconComponent(tab.id);
            const isActive = isActiveTab(tab.id);
            return (
              // A REAL BUTTON, NOT A DIV WITH onClick. Every item here — the
              // whole of Settings navigation, "Log out" included — used to be
              // a plain <Box onClick>. That renders a <div> with no role, no
              // tabindex and no href. A keyboard could not reach any of them
              // and assistive technology read the labels as plain text. The
              // accessibility tree of a live deployment showed all eleven as
              // StaticText.
              <Box
                key={tab.id}
                component="button"
                type="button"
                aria-current={isActive ? 'page' : undefined}
                onClick={() => handleItemClick(tab.id)}
                sx={native ? nativeItemSx(isActive) : menuItemSx(isActive)}
              >
                <Box sx={native ? nativeIconSx : iconWrapperSx(isActive)}>
                  <SvgIcon
                    component={IconComponent}
                    inheritViewBox
                    sx={{ width: '1rem', height: '1rem' }}
                  />
                </Box>
                <Box
                  component="span"
                  sx={native ? nativeItemTextSx : menuItemTextSx(isActive)}
                >
                  {tab.label}
                </Box>
              </Box>
            );
          })}
        </Box>
      )),
    [sections, isActiveTab, handleItemClick, native],
  );

  return (
    <Box sx={native ? nativeDrawerSx : drawerSx}>
      <Box sx={native ? nativeHeaderSx : headerSx}>
        <Box
          component="span"
          sx={native ? nativeHeaderTextSx : headerTextSx}
        >
          {t('shared.ui.settings.drawer.title', 'Settings')}
        </Box>
      </Box>

      <Box sx={native ? nativeMenuContainerSx : menuContainerSx}>{renderedSections}</Box>
    </Box>
  );
});

/** @type {MuiSx} */
const drawerSx: SxProps<Theme> = (theme) => ({
  width: SETTINGS_LAYOUT.DRAWER_WIDTH,
  minWidth: SETTINGS_LAYOUT.DRAWER_WIDTH,
  maxWidth: SETTINGS_LAYOUT.DRAWER_WIDTH,
  borderRight: `0.0625rem solid ${theme.vars.palette.border.table ?? 'transparent'}`,
  backgroundColor: theme.vars.palette.background.tabPanel,
  display: 'flex',
  flexDirection: 'column',
  height: '100%',
  boxSizing: 'border-box',
});

/*
 * A fixed 60px bar, the same as DrawerPageHeader, so this
 * column's rule lines up with the page header's rule beside it. The height
 * used to come from padding plus the title's line box; when `headingSmall`'s
 * leading moved from a fixed 24px to a 1.43 ratio (20px) the bar shrank to
 * 55px and left a 5px step where the two rules meet. It does not shrink: the
 * menu below scrolls when its rows outgrow the drawer, and without
 * `flexShrink: 0` the bar gave up a few pixels to every row added (the column
 * is a flex container), moving the rule and the whole list up with it.
 */
const headerSx: SxProps<Theme> = (theme) => ({
  height: '3.75rem',
  flexShrink: 0,
  boxSizing: 'border-box',
  display: 'flex',
  alignItems: 'center',
  padding: '0 1rem 0 1.5rem',
  borderBottom: `0.0625rem solid ${theme.vars.palette.border.table ?? 'transparent'}`,
});

/*
 * `headingSmall`, NOT a hand-written 1rem/500.
 *
 * The baseline renders this title as
 * `<Typography variant="headingSmall">` (`SettingsDrawer.jsx:125`), which is
 * 0.875rem/600. This port wrote 1rem/500 instead, so the drawer title was two
 * steps off production in both axes: measured on a live deployment the title
 * computes to `14px/600/24px`, and this app drew `16px/500/24px`. The extra
 * 2px of line box also pushed the whole nav list down by 1px against the
 * reference. Take the size and weight from the typography token so the two
 * cannot drift apart again.
 */
const headerTextSx: SxProps<Theme> = (theme) => ({
  color: theme.vars.palette.text.secondary,
  fontSize: theme.typography.headingSmall.fontSize,
  fontWeight: theme.typography.headingSmall.fontWeight,
  lineHeight: theme.typography.headingSmall.lineHeight,
});

const menuContainerSx: SxProps<Theme> = {
  display: 'flex',
  flexDirection: 'column',
  boxSizing: 'border-box',
  maxWidth: '100%',
  overflow: 'auto',
};

const sectionGroupSx: SxProps<Theme> = {
  display: 'flex',
  flexDirection: 'column',
  gap: '0.5rem',
  // Baseline `SettingsDrawer.jsx:180`. Without it PERSONAL's last row sat
  // flush against the bottom of the drawer and the two groups read as one.
  marginBottom: '1rem',
};

const sectionHeaderSx: SxProps<Theme> = (theme) => ({
  display: 'block',
  color: theme.vars.palette.text.metrics,
  ...typeScale(theme.typography.subtitle),
  textTransform: 'uppercase',
  // Baseline `SettingsDrawer.jsx:190`: the group label lines up with the
  // "Settings" title above it (both 1.5rem from the drawer's left edge), not
  // with the nav rows' 1rem.
  padding: '1rem 1rem 1rem 1.5rem',
});

const sectionDividerSx: SxProps<Theme> = (theme) => ({
  borderColor: theme.vars.palette.border.table,
  margin: 0,
});

