import { describe, expect, it } from 'vitest';

import { buildEliteaTheme, DEFAULT_BRAND_PACK } from '@/shared/brand';

import { withDesktopComponents } from './desktopTheme';

const web = buildEliteaTheme(DEFAULT_BRAND_PACK);
const desktop = withDesktopComponents(web);

const NAMES = ['headingLarge', 'headingMedium', 'headingSmall', 'labelStrong', 'labelMedium', 'bodyMedium', 'labelSmall', 'bodySmall', 'subtitle'] as const;

describe('the desktop type ladder', () => {
  // A variant that the desktop's size table does not name keeps the web size, next to labels one pixel smaller.
  it.each(NAMES)('%s has a desktop size of its own', (name) => {
    expect(desktop.typography[name].fontSize).not.toBe(web.typography[name].fontSize);
  });

  it('keeps the variants of one web size at one desktop size', () => {
    for (const name of ['labelStrong', 'labelMedium', 'headingSmall'] as const) {
      expect(desktop.typography[name].fontSize, name).toBe(desktop.typography.bodyMedium.fontSize);
    }
  });

  // 11px * 1.5 is 16.5px, and with that line the letters stand further from the middle of a chip than with 1.4.
  it.each(['labelSmall', 'subtitle', 'button'] as const)('%s keeps its own line, not the one of the web', (name) => {
    expect(web.typography[name].lineHeight).toBe(1.5);
    expect(desktop.typography[name].lineHeight).toBe(1.4);
    // Read from labelStrong, not written again: a written line height is one more for check 10.
    expect(desktop.typography[name].lineHeight).toBe(web.typography.labelStrong.lineHeight);
  });

  it.each(['overline'] as const)('%s has the 12px of the web, so it takes the line of the web too', (name) => {
    expect(desktop.typography[name].fontSize).toBe(web.typography[name].fontSize);
    expect(desktop.typography[name].lineHeight).toBe(1.5);
  });

  it('keeps the weight of the web variant', () => {
    expect(desktop.typography.labelStrong.fontWeight).toBe(600);
  });
});

describe('the desktop switch', () => {
  it('has the look of the web switch: the knob inside the track', () => {
    expect(web.components?.MuiSwitch?.styleOverrides?.sizeSmall).toBeDefined();
    expect(desktop.components?.MuiSwitch?.styleOverrides).toBe(web.components?.MuiSwitch?.styleOverrides);
  });
});
