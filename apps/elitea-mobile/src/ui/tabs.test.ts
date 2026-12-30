import { resolveDesign } from '@/design/resolve';

import { BOTTOM_BARS_CLEARANCE, bottomAccessoryAvailable, bottomBarsClearance, nativeTabsProps, TAB_BAR_MINIMIZES } from './tabs';

const { colors } = resolveDesign({ scheme: 'light', platform: 'ios' });

describe('the tab bar (docs/design-system.md §4.12)', () => {
  it('minimises while a list scrolls down, behind the one constant', () => {
    expect(TAB_BAR_MINIMIZES).toBe(true);
    expect(nativeTabsProps(colors, 'ios').minimizeBehavior).toBe('onScrollDown');
    expect(nativeTabsProps(colors, 'android').minimizeBehavior).toBe(TAB_BAR_MINIMIZES ? 'onScrollDown' : 'never');
  });

  it('has the bottom accessory on iOS 26 and later only', () => {
    expect(bottomAccessoryAvailable('ios', 26)).toBe(true);
    expect(bottomAccessoryAvailable('ios', 27)).toBe(true);
    expect(bottomAccessoryAvailable('ios', 18)).toBe(false);
    expect(bottomAccessoryAvailable('android', 0)).toBe(false);
    expect(bottomAccessoryAvailable('android', 35)).toBe(false);
  });

  it('adds room at the end of a list only where the accessory covers rows', () => {
    expect(bottomBarsClearance('ios', 26)).toBe(BOTTOM_BARS_CLEARANCE);
    expect(bottomBarsClearance('ios', 18)).toBe(0);
    expect(bottomBarsClearance('android', 0)).toBe(0);
    // The accessory is a line (about 52 pt) plus the system's gap: the last row must clear it.
    expect(BOTTOM_BARS_CLEARANCE).toBeGreaterThanOrEqual(64);
  });
});
