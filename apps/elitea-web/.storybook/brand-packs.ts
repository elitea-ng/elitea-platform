import { BrandPack, DEFAULT_BRAND_PACK } from '../src/shared/brand';
import { formatHex, hslaToRgba } from '../src/shared/brand/color';

/**
 * The brand packs a story can render in (`globals.brand`, `.storybook/preview.tsx`).
 *
 * `compact` is the default pack in compact density: the spacing unit is 6 px
 * instead of 8 (`buildTheme.ts`, `spacing`).
 *
 * `foreign` is the hostile pack of `src/shared/brand/__tests__/brandPack.contract.test.ts`
 * (ADR-0024: every screen must survive a foreign brand): another hue, zero
 * radii, a serif font, a larger type scale, compact density, another product
 * name and no scheme records, so every colour comes from the hue derivation.
 * It also sets `brand.onBrand`, as ADR-0062 decision 4 asks of a brand: the
 * derived label on its light green fill is 1.41:1, black is 14:1.
 * Colours are computed, not written: a colour literal fails `elitea/no-raw-color`.
 */
const FOREIGN_HUE_DEGREES = 90;

export const BRAND_PACKS = {
  default: DEFAULT_BRAND_PACK,
  compact: BrandPack.parse({ ...DEFAULT_BRAND_PACK, shape: { ...DEFAULT_BRAND_PACK.shape, density: 'compact' } }),
  foreign: BrandPack.parse({
    ...DEFAULT_BRAND_PACK,
    id: 'hostile',
    version: '9.9.9',
    product: { name: 'Contoso Machina', shortName: 'CM' },
    typography: {
      fontFamily: 'Georgia, "Times New Roman", serif',
      fontFamilyMono: 'Consolas, monospace',
      baseSize: 18,
      scale: 1.5,
    },
    shape: { radiusSm: 0, radiusMd: 0, radiusLg: 0, radiusPill: 0, density: 'compact' },
    brand: {
      hue: formatHex(hslaToRgba({ h: FOREIGN_HUE_DEGREES, s: 0.72, l: 0.5, a: 1 })),
      onBrand: formatHex({ r: 0, g: 0, b: 0, a: 1 }),
    },
    schemes: { light: {}, dark: {} },
  }),
} as const;

export type BrandPackName = keyof typeof BRAND_PACKS;
