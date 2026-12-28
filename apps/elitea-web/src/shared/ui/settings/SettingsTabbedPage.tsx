import { Suspense, useCallback, useId, type ReactNode, type SyntheticEvent } from 'react';

import Box from '@mui/material/Box';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';

import { BaseTab } from '../BaseTab';
import { BaseTabs } from '../BaseTabs';

export interface SettingsTabDefinition<T extends string> {
  readonly id: T;
  readonly label: string;
  /** The part's screen. Built from a lazy component, so only the open part's code and data load. */
  readonly render: () => ReactNode;
}

export interface SettingsTabbedPageProps<T extends string> {
  /** The parts the person may see, in strip order. */
  readonly tabs: readonly SettingsTabDefinition<T>[];
  readonly active: T;
  /** The part to render when `active` is not among `tabs` (a page with no visible part). */
  readonly fallback: SettingsTabDefinition<T>;
  readonly showStrip: boolean;
  /** Names the strip for a screen reader ("Webhooks parts"). */
  readonly ariaLabel: string;
  readonly onSelect: (tab: T) => void;
}

/**
 * A Settings page made of parts: a strip of tabs above the open part.
 *
 * The strip is MUI's own tab pattern (`tablist`, `tab`, `aria-selected`, arrow
 * keys, Home and End); the open part is its `tabpanel`. Only the open part is
 * mounted, so a part's code and requests wait until it is opened. A part whose
 * form is open sits in a dialog, which blocks the strip, so a change in
 * progress cannot be dropped by a tab switch.
 */
export function SettingsTabbedPage<T extends string>({
  tabs,
  active,
  fallback,
  showStrip,
  ariaLabel,
  onSelect,
}: SettingsTabbedPageProps<T>) {
  const base = useId();
  const current = tabs.find((tab) => tab.id === active) ?? fallback;
  const tabId = (id: string) => `${base}-tab-${id}`;
  const panelId = (id: string) => `${base}-panel-${id}`;
  const handleChange = useCallback((_event: SyntheticEvent, value: T) => onSelect(value), [onSelect]);

  return (
    <Box sx={rootSx}>
      {showStrip ? (
        <Box sx={stripSx}>
          <BaseTabs value={current.id} onChange={handleChange} aria-label={ariaLabel} variant="scrollable" scrollButtons="auto">
            {tabs.map((tab) => (
              <BaseTab
                key={tab.id}
                value={tab.id}
                label={tab.label}
                id={tabId(tab.id)}
                aria-controls={panelId(tab.id)}
              />
            ))}
          </BaseTabs>
        </Box>
      ) : null}
      <Box
        role={showStrip ? 'tabpanel' : undefined}
        id={panelId(current.id)}
        aria-labelledby={showStrip ? tabId(current.id) : undefined}
        sx={panelSx}
      >
        <Suspense fallback={<output>{t('routes.pending', 'Loading…')}</output>}>
          {current.render()}
        </Suspense>
      </Box>
    </Box>
  );
}

const rootSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', height: '100%', minHeight: 0 };

const stripSx: SxProps<Theme> = (theme) => ({
  flexShrink: 0,
  paddingBlock: 0,
  paddingInline: theme.spacing(3),
  borderBottom: `0.0625rem solid ${theme.vars.palette.border.table ?? 'transparent'}`,
});

const panelSx: SxProps<Theme> = { flex: 1, minHeight: 0, overflow: 'hidden' };
