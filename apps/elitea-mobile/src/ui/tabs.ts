import type { SemanticColors } from '@/design/tokens';

import type { UiPlatform } from './platform';
import { iosMajor } from './header';
import { uiPlatform } from './platform';

/**
 * Whether the tab bar minimises while a list scrolls down (iOS 26: the bar shrinks to one small
 * button, and the "Message…" line joins it). The ONE switch for it: set it to `false` to keep the
 * bar whole. It was off once because the small button covered the last rows of a list; the lists
 * now end with `BOTTOM_BARS_CLEARANCE` so the last row can always be scrolled clear.
 */
export const TAB_BAR_MINIMIZES = true;

/**
 * How far the end of a list sits above the bottom of its scroll view on iOS 26, where the tab bar
 * and its accessory (the "Message…" line, about 52 pt, and the gap the system leaves) may cover
 * the last rows. The system may add part of this itself, which only leaves a little more room.
 */
export const BOTTOM_BARS_CLEARANCE = 72;

/** The iOS version that has the tab bar accessory and the separate Search button. */
export const BOTTOM_ACCESSORY_MIN_IOS = 26;

/** The "Message…" bar is the tab bar's accessory (iOS 26+); elsewhere it is a fixed bar of ours. */
export function bottomAccessoryAvailable(on: UiPlatform = uiPlatform, major: number = iosMajor()): boolean {
  return on === 'ios' && major >= BOTTOM_ACCESSORY_MIN_IOS;
}

/** The extra room at the end of a list for the bars over it: only the iOS 26 accessory covers rows. */
export function bottomBarsClearance(on: UiPlatform = uiPlatform, major: number = iosMajor()): number {
  return bottomAccessoryAvailable(on, major) ? BOTTOM_BARS_CLEARANCE : 0;
}

/**
 * Props of the app's `NativeTabs` (docs/design-system.md §4.12), shared by the signed-in tabs
 * and the design gallery's tab preview so both draw the same bar.
 *
 * iOS 26+: the system Liquid Glass tab bar, SF Symbols with the
 * filled variant when selected, tinted with the (corrected) accent; a sidebar on iPad. The
 * system draws the bar itself, so no colours beyond the tint are set on iOS.
 * Android: the Material 3 navigation bar, labels always shown, the active indicator pill in
 * `accentSoft` with the icon in `accentSoftOn`, a `surface` bar under edge-to-edge.
 */
export function nativeTabsProps(colors: SemanticColors, on: UiPlatform = uiPlatform) {
  const shared = {
    tintColor: colors.accent,
    minimizeBehavior: TAB_BAR_MINIMIZES ? ('onScrollDown' as const) : ('never' as const),
    sidebarAdaptable: true,
    badgeBackgroundColor: colors.badge,
    badgeTextColor: colors.badgeText,
  };
  if (on !== 'android') return shared;
  return {
    ...shared,
    backgroundColor: colors.surface,
    indicatorColor: colors.accentSoft,
    rippleColor: colors.accentSoft,
    iconColor: { default: colors.textSecondary, selected: colors.accentSoftOn },
    labelStyle: { default: { color: colors.textSecondary }, selected: { color: colors.textPrimary } },
    labelVisibilityMode: 'labeled' as const,
  };
}
