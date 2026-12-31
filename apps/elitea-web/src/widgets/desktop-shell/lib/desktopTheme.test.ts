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

  it('keeps the weight of the web variant', () => {
    expect(desktop.typography.labelStrong.fontWeight).toBe(600);
  });
});
