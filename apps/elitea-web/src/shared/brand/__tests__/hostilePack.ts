import { formatHex, hslaToRgba } from '../color';
import { BrandPack } from '../schema';
import { DEFAULT_BRAND_PACK } from '../tokens';

/**
 * The hostile pack: a different hue, compact density, zero radii, different
 * fonts, a different product name — and NO scheme records at all. The brand
 * contract test and the foreign-brand stories (`.storybook/brand-packs.ts`)
 * render it, so a new hostile trait reaches both.
 *
 * Empty records are the strongest available form of the spec's "different
 * hue" requirement: with nothing stated, every one of the 362 token ids has
 * to come out of the hue derivation, so the assertion measures the
 * derivation rather than a hand-written second palette.
 *
 * The hue is computed rather than written, both because a colour literal in
 * this file would (correctly) fail R-T1, and because stating it in degrees
 * makes the distance from the two baseline anchors explicit: 90° against
 * cyan's ~187° and magenta's ~291°.
 */
const HOSTILE_HUE_DEGREES = 90;
export const HOSTILE_BRAND_PACK = BrandPack.parse({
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
  brand: { hue: formatHex(hslaToRgba({ h: HOSTILE_HUE_DEGREES, s: 0.72, l: 0.5, a: 1 })) },
  schemes: { light: {}, dark: {} },
});

/**
 * The same brand with `brand.onBrand`, as ADR-0062 decision 4 asks of a
 * brand: the derived label on its light green fill is 1.41:1, black is 14:1.
 */
export const HOSTILE_BRAND_PACK_WITH_LABEL = BrandPack.parse({
  ...HOSTILE_BRAND_PACK,
  brand: { ...HOSTILE_BRAND_PACK.brand, onBrand: formatHex({ r: 0, g: 0, b: 0, a: 1 }) },
});
